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
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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

// Runner executes claude, hands each line of output to line as it arrives,
// and returns the combined output. Injected so the API can be tested without
// Claude installed.
type Runner func(ctx context.Context, dir string, args []string, env []string, line func([]byte)) ([]byte, error)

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
func shellRun(ctx context.Context, dir string, args []string, env []string, line func([]byte)) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Dir = dir
	// Last, so a session's entry can never undo the box's own.
	cmd.Env = append(append(os.Environ(), env...), "IS_SANDBOX=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = 5 * time.Second
	// One writer for both streams, so exec copies them through a single pipe
	// and a stderr line can never split a stdout one.
	out := &lines{line: line}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	return out.all.Bytes(), err
}

// lines keeps everything written to it and hands on each complete line.
type lines struct {
	all     bytes.Buffer
	pending []byte
	line    func([]byte)
}

func (l *lines) Write(p []byte) (int, error) {
	l.all.Write(p)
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
	out, err := c.run(ctx, r.Dir, Args(r), env, line)
	if err != nil && (!r.Fresh && strings.Contains(string(out), noConversation) || r.Fresh && strings.Contains(string(out), idInUse)) {
		r.Fresh = !r.Fresh
		out, err = c.run(ctx, r.Dir, Args(r), env, line)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("claude: %w: %s", err, trim(string(out)))
	}
	return Parse(out)
}

type printed struct {
	Result     string `json:"result"`
	SessionID  string `json:"session_id"`
	NumTurns   int    `json:"num_turns"`
	IsError    bool   `json:"is_error"`
	DurationMS int    `json:"duration_ms"`
}

// Parse reads print mode's JSON result.
//
// The result is the last object printed, not the only one: Claude announces the model it
// resolved in an object of its own before answering, and a decode of the whole buffer fails
// on the second top-level value. Taking the last one costs nothing when there is only one.
func Parse(out []byte) (*Result, error) {
	// Claude may also print warnings before the first object; decode from the first
	// brace rather than failing on them.
	body := out
	if i := indexBrace(body); i > 0 {
		body = body[i:]
	}
	var raw *printed
	decoder := json.NewDecoder(bytes.NewReader(body))
	for {
		var next printed
		err := decoder.Decode(&next)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse claude output: %w: %s", err, trim(string(out)))
		}
		raw = &next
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

func indexBrace(b []byte) int {
	for i, c := range b {
		if c == '{' {
			return i
		}
	}
	return -1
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
