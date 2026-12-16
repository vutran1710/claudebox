package tmux

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// These tests drive the real tmux on this machine: cbx has no remote
// dependency, so it is fully testable on a laptop.

// live returns a Client that starts a cheap long-running command instead of
// Claude Code, and cleans up whatever it created.
func live(t *testing.T) (*Client, string) {
	t.Helper()
	if _, err := Shell("command -v tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	c := New().WithCommand("sleep 300")
	name := fmt.Sprintf("cbxtest-%d-%s", os.Getpid(), t.Name())
	t.Cleanup(func() { c.Kill(name) })
	return c, name
}

func TestSessionLifecycle(t *testing.T) {
	c, name := live(t)
	if c.Has(name) {
		t.Fatalf("%q already exists before the test started", name)
	}
	// An agent cleaning up kills sessions that were never started.
	if err := c.Kill(name); err != nil {
		t.Errorf("Kill on an absent session: %v", err)
	}
	if err := c.Start(name, os.TempDir()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !c.Has(name) {
		t.Error("Has = false immediately after Start")
	}
	if names, err := c.List(); err != nil || !slices.Contains(names, name) {
		t.Errorf("List = %v, %v; missing %q", names, err, name)
	}
	// Replacing a running session silently destroys work in progress.
	if err := c.Start(name, os.TempDir()); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("second Start: err = %v, want it to say the session is already running", err)
	}
	if !c.Has(name) {
		t.Error("the original session died despite the refusal")
	}
	if err := c.Kill(name); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if c.Has(name) {
		t.Error("Has = true after Kill")
	}
}

func TestCaptureReadsThePane(t *testing.T) {
	c, name := live(t)
	c.WithCommand(`bash -c 'echo CBX_MARKER_9f3a; sleep 300'`)
	if err := c.Start(name, os.TempDir()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	var pane string
	for range 20 {
		if pane, _ = c.Capture(name, 20); strings.Contains(pane, "CBX_MARKER_9f3a") {
			return
		}
		Shell("sleep 0.2")
	}
	t.Errorf("marker never appeared in the pane; got:\n%s", pane)
}

// A session name is user input that reaches tmux through a shell.
func TestNamesWithShellMetacharactersAreQuotedNotExecuted(t *testing.T) {
	c, _ := live(t)
	canary := os.TempDir() + "/cbx-canary-should-not-exist"
	os.Remove(canary)
	name := "x; touch " + canary
	t.Cleanup(func() { c.Kill(name); os.Remove(canary) })

	c.Start(name, os.TempDir()) // whether tmux accepts the name does not matter
	if _, err := os.Stat(canary); err == nil {
		t.Fatal("a session name executed as a shell command — quoting is broken")
	}
}

func TestFindRemoteControlURL(t *testing.T) {
	for _, tc := range []struct{ pane, want string }{
		{"noise\n  https://claude.ai/code/session_01ABC  \nmore", "https://claude.ai/code/session_01ABC"},
		{"https://claude.com/code/session_XYZ", "https://claude.com/code/session_XYZ"},
		{"nothing here", ""},
		{"a https://example.com/code/session_x b", ""},
	} {
		if got := FindRemoteControlURL(tc.pane); got != tc.want {
			t.Errorf("FindRemoteControlURL(%q) = %q, want %q", tc.pane, got, tc.want)
		}
	}
}

// The three tests below each pin a bug found by running the real binary; each
// cost a 60-second timeout and a session with no URL.

// cbx creates the project directory, so Claude asks to trust it every time;
// missing it types /remote-control into a prompt that is not listening.
func TestStartupPromptsIncludeTheTrustQuestion(t *testing.T) {
	if !slices.ContainsFunc(startupPrompts, func(p string) bool { return strings.Contains(p, "trust") }) {
		t.Error("startupPrompts does not cover the trust-this-folder question")
	}
}

// Asking before Claude is up sends the command into nothing.
func TestIsReady(t *testing.T) {
	for _, tc := range []struct {
		pane string
		want bool
	}{
		{"❯ ", true},
		{"  ⏵⏵ bypass permissions on (shift+tab to cycle)", true},
		{"  ? for shortcuts", true},
		{"", false},
		{" Quick safety check: Is this a project you created or one you trust?", false},
	} {
		if got := isReady(tc.pane); got != tc.want {
			t.Errorf("isReady(%q) = %v, want %v", tc.pane, got, tc.want)
		}
	}
}

// Text and Enter together arrive before Claude registers the slash command,
// and it answers as if the text were a prompt.
func TestRemoteControlIsSentAsTwoKeystrokes(t *testing.T) {
	var sent []string
	c := (&Client{command: "x"}).WithRunner(func(script string) (string, error) {
		sent = append(sent, script)
		if strings.Contains(script, "capture-pane") {
			return "❯ ", nil // ready, no URL — forces the ask path
		}
		return "", nil
	})
	c.EnableRemoteControl("s", 6*time.Second)

	textIdx := slices.IndexFunc(sent, func(s string) bool { return strings.Contains(s, "/remote-control") })
	if textIdx < 0 {
		t.Fatalf("/remote-control was never sent: %v", sent)
	}
	if !slices.ContainsFunc(sent[textIdx+1:], func(s string) bool { return strings.HasSuffix(strings.TrimSpace(s), "Enter") }) {
		t.Fatalf("Enter was never sent separately after the command: %v", sent)
	}
	if strings.Contains(sent[textIdx], "Enter") {
		t.Errorf("command and Enter went in one send-keys: %q", sent[textIdx])
	}
}
