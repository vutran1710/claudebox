// Package claude drives Claude Code in print mode.
//
// This is the seam the API queries through, and the reason it exists rather
// than reusing internal/tmux: a headless query needs an answer back, and
// scraping one out of a pane is the most fragile code in this project. Print
// mode returns a JSON object and an exit code instead, and skips the
// workspace trust dialog that made pane-driven startup unreliable.
//
// Argv construction is pure and lives apart from the exec, so what gets run is
// asserted as a value without a real Claude anywhere near the test.
package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Permission modes Claude Code accepts. Validated when a session is created,
// so an invalid one is refused by the API rather than by a child process
// nobody is watching.
const (
	AcceptEdits       = "acceptEdits"
	Auto              = "auto"
	BypassPermissions = "bypassPermissions"
	Manual            = "manual"
)

// DefaultPermissionMode is what a headless session runs as when none is named.
//
// acceptEdits, not bypassPermissions, and the difference is the whole
// boundary. Measured against Claude Code 2.1.236: under bypassPermissions a
// deny rule is ignored entirely — a session told to overwrite a protected
// file did so — while under acceptEdits the same rule blocked it and the
// session still wrote its own output and ran a shell command unattended.
//
// The original reasoning for bypassPermissions was that a query has nobody to
// answer a prompt, so a prompting session stalls. That is true and it does not
// require discarding every rule: acceptEdits does not prompt for edits.
const DefaultPermissionMode = AcceptEdits

// Effort levels Claude Code accepts.
const (
	Low    = "low"
	Medium = "medium"
	High   = "high"
	XHigh  = "xhigh"
	Max    = "max"
)

// ValidEffort reports whether a level is one Claude Code accepts. A closed
// set, so a typo is refused at session creation rather than by a child
// process nobody is watching.
func ValidEffort(e string) bool {
	switch e {
	case "", Low, Medium, High, XHigh, Max:
		return true
	}
	return false
}

// model names are an open set — aliases like "opus", full names like
// "claude-fable-5", and context variants like "opus[1m]" — so this validates
// the shape rather than a list that would go stale with every release.
//
// The leading character matters most: --model takes its value before the "--"
// that ends option parsing, so a value beginning with a dash would be read as
// another flag. Third time this distinction has come up in this project.
var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._\[\]-]{0,63}$`)

// ValidModel reports whether a model name is safe to pass as an argument.
func ValidModel(m string) bool { return m == "" || modelName.MatchString(m) }

// ValidPermissionMode reports whether a mode is one Claude Code accepts.
func ValidPermissionMode(m string) bool {
	switch m {
	case "", AcceptEdits, Auto, BypassPermissions, Manual:
		return true
	}
	return false
}

// Request is one turn to run against a conversation.
type Request struct {
	Dir          string
	Prompt       string
	SessionID    string
	SystemPrompt string
	// PermissionMode is empty for DefaultPermissionMode.
	PermissionMode string
	// SettingsPath carries the calling key's deny rules. Measured against
	// Claude Code 2.1.236: under acceptEdits these are enforced, and under
	// bypassPermissions they are ignored — which is why no key may carry
	// that mode.
	SettingsPath string
	// Model and Effort are empty for whatever the box is configured to use.
	Model  string
	Effort string
	// Fresh creates the conversation rather than resuming it. True for the
	// first turn, and again when a resume finds no conversation to continue.
	Fresh bool
	// Env is the session's, fixed at creation. Claude Code starts its MCP
	// servers as children, so this is how a tool learns who the run is for.
	Env map[string]string
	// OnEvent, when set, receives each event as the turn produces it.
	OnEvent func(Event)
	// OnStderr, when set, receives each line Claude writes to stderr.
	OnStderr func([]byte)
}

// Result is what print mode reports back.
type Result struct {
	Answer string
	// SessionID is the conversation Claude actually used. It is not always
	// the one asked for: a command handled locally forks a new id and reports
	// success, so the caller must compare rather than assume.
	SessionID  string
	Turns      int
	IsError    bool
	DurationMS int
}

// Args builds the command line for a request. Pure, so the flags are testable
// without running anything.
func Args(r Request) []string {
	// Streamed, so a watcher sees the turn as it happens; the last line is
	// still the result object --output-format json would have printed.
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages"}
	if r.Fresh {
		// The conversation does not exist yet; --resume would fail.
		args = append(args, "--session-id", r.SessionID)
	} else {
		args = append(args, "--resume", r.SessionID)
	}
	mode := r.PermissionMode
	if mode == "" {
		mode = DefaultPermissionMode
	}
	args = append(args, "--permission-mode", mode)
	if r.SettingsPath != "" {
		args = append(args, "--settings", r.SettingsPath)
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	if r.Effort != "" {
		args = append(args, "--effort", r.Effort)
	}
	if r.SystemPrompt != "" {
		// Append, never replace: the box's own CLAUDE.md still applies.
		args = append(args, "--append-system-prompt", r.SystemPrompt)
	}
	// Last, and after every flag, so a prompt beginning with a dash cannot be
	// read as one.
	return append(args, "--", r.Prompt)
}

// noConversation is how print mode reports a --resume it cannot satisfy. It
// is plain text on stderr, not JSON, so it can never be mistaken for a result.
const noConversation = "No conversation found with session ID"

// idInUse is how print mode refuses to create a conversation whose id already
// has a transcript.
const idInUse = "is already in use"

// Runner executes claude, hands each stdout line to line and each stderr line
// to stderr as they arrive, and returns both streams combined. Injected so the
// API can be tested without Claude installed.
type Runner func(ctx context.Context, dir string, args []string, env []string, line, stderr func([]byte)) ([]byte, error)

type Client struct {
	run Runner
	bin string
}

func New() *Client { return &Client{run: shellRun, bin: "claude"} }

// WithRunner exists for tests.
func (c *Client) WithRunner(r Runner) *Client { c.run = r; return c }

// shellRun runs claude in dir, in its own process group.
//
// The process group is what makes cancellation complete: killing only the
// parent leaves its children running, writing to a transcript nothing is
// tracking. Cancel sends SIGTERM to the group and WaitDelay escalates, so a
// child that ignores it still goes.
func shellRun(ctx context.Context, dir string, args []string, env []string, line, stderr func([]byte)) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Dir = dir
	// Last, so a session's entry can never undo the box's own.
	cmd.Env = append(append(os.Environ(), env...), "IS_SANDBOX=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = 5 * time.Second
	// A pipe each, so a stderr line never lands among the events; the
	// combined copy keeps the retry checks and error messages seeing both.
	all := &combined{}
	cmd.Stdout, cmd.Stderr = &lines{all: all, line: line}, &lines{all: all, line: stderr}
	err := cmd.Run()
	return all.bytes(), err
}

// combined is both streams in arrival order; exec writes them concurrently.
type combined struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *combined) write(p []byte) { c.mu.Lock(); defer c.mu.Unlock(); c.buf.Write(p) }
func (c *combined) bytes() []byte  { c.mu.Lock(); defer c.mu.Unlock(); return c.buf.Bytes() }

// lines copies a stream into all and hands on each complete line.
type lines struct {
	all     *combined
	pending []byte
	line    func([]byte)
}

func (l *lines) Write(p []byte) (int, error) {
	l.all.write(p)
	l.pending = append(l.pending, p...)
	for {
		i := bytes.IndexByte(l.pending, '\n')
		if i < 0 {
			return len(p), nil
		}
		l.line(l.pending[:i])
		l.pending = l.pending[i+1:]
	}
}

// Query runs one turn and returns the answer.
//
// A request that asks to resume a conversation which does not exist is retried
// as a fresh one. That is not defensive: the server can die between finishing
// a turn and recording that it happened, leaving a row that believes in a
// conversation nothing created. The reverse is retried too: a first turn
// cancelled mid-run is never counted, yet its transcript exists.
func (c *Client) Query(ctx context.Context, r Request) (*Result, error) {
	env := make([]string, 0, len(r.Env))
	for _, name := range slices.Sorted(maps.Keys(r.Env)) {
		env = append(env, name+"="+r.Env[name])
	}
	line := func(l []byte) {
		if r.OnEvent == nil {
			return
		}
		for _, e := range Events(l) {
			r.OnEvent(e)
		}
	}
	stderr := func(l []byte) {
		if r.OnStderr != nil {
			r.OnStderr(l)
		}
	}
	out, err := c.run(ctx, r.Dir, Args(r), env, line, stderr)
	if err != nil && (!r.Fresh && strings.Contains(string(out), noConversation) || r.Fresh && strings.Contains(string(out), idInUse)) {
		r.Fresh = !r.Fresh
		out, err = c.run(ctx, r.Dir, Args(r), env, line, stderr)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &OutputError{fmt.Errorf("claude: %w: %s", err, trim(string(out))), out}
	}
	res, err := Parse(out)
	if err != nil {
		return nil, &OutputError{err, out}
	}
	return res, nil
}

// OutputError is a failed turn together with everything Claude printed, so the
// caller can log the end of it rather than only the start the message quotes.
type OutputError struct {
	Err    error
	Output []byte
}

func (e *OutputError) Error() string { return e.Err.Error() }
func (e *OutputError) Unwrap() error { return e.Err }

type printed struct {
	Result     string `json:"result"`
	SessionID  string `json:"session_id"`
	NumTurns   int    `json:"num_turns"`
	IsError    bool   `json:"is_error"`
	DurationMS int    `json:"duration_ms"`
}

// Parse reads print mode's JSON result: the last object printed. Claude prints
// others before it, and stderr shares the pipe, so any line that is not an
// object is skipped rather than failing the turn.
func Parse(out []byte) (*Result, error) {
	var raw *printed
	for _, line := range bytes.Split(out, []byte("\n")) {
		var next printed
		if json.Unmarshal(line, &next) == nil {
			raw = &next
		}
	}
	if raw == nil {
		return nil, fmt.Errorf("parse claude output: no JSON object in: %s", trim(string(out)))
	}
	return &Result{
		Answer:     raw.Result,
		SessionID:  raw.SessionID,
		Turns:      raw.NumTurns,
		IsError:    raw.IsError,
		DurationMS: raw.DurationMS,
	}, nil
}

func trim(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		return s[:400] + "…"
	}
	return s
}

// TranscriptPath is where Claude Code keeps a conversation.
//
// The directory is the working directory with every separator and dot turned
// into a dash, which is derivable from what the session row already stores —
// so deleting a session can delete its history without recording a second
// path that could drift from the first.
func TranscriptPath(home, dir, sessionID string) string {
	// Symlinks are resolved first, because Claude Code names the directory by
	// its real path: a session started in /tmp on a Mac files its transcript
	// under /private/tmp, and looking for the other one finds nothing.
	abs := dir
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		abs = resolved
	} else if resolved, err := filepath.Abs(dir); err == nil {
		abs = resolved
	}
	escaped := strings.NewReplacer("/", "-", ".", "-", "_", "-").Replace(abs)
	return filepath.Join(home, ".claude", "projects", escaped, sessionID+".jsonl")
}
