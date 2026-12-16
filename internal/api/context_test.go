package api

// Context is how a session gets the knowledge it needs before its first turn. cbx knows nothing about what
// the files mean, only that they are under the box's Claude directory and that the session must have them.
// They go in the session's CLAUDE.md, which Claude Code re-reads every turn, unlike the system prompt.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// knowledge writes files into the box's ~/.claude, as cbx-setuptool migrate would.
func knowledge(t *testing.T, files map[string]string) *harness {
	h := answering(t, answers("s", "hi"))
	writeFiles(t, h.KnowledgeRoot(), files)
	return h
}

func claudeMD(h *harness, session string) string {
	sess, _ := h.Store.Get(session)
	if sess == nil {
		h.t.Fatalf("no session %q", session)
	}
	body, _ := os.ReadFile(filepath.Join(sess.Dir, "CLAUDE.md"))
	return string(body)
}

func TestContextAtCreation(t *testing.T) {
	h := knowledge(t, map[string]string{
		"domains/billing.md":   "# Billing\nInvoices settle net-30.",
		"clients/northwind.md": "# Northwind\nAccount code NW-77.",
	})
	secret := filepath.Join(t.TempDir(), "secret.md")
	writeFiles(t, "/", map[string]string{secret: "PRIVATE"})
	os.Symlink(secret, filepath.Join(h.KnowledgeRoot(), "sneaky.md"))
	create := func(name string, context ...string) map[string]any {
		return map[string]any{"name": name, "context": context}
	}
	cases := []exchange{
		{"POST", "/sessions", create("report", "domains/billing.md", "clients/northwind.md"), 201, ""},
		// "What did this report know" has an answer after the fact.
		{"GET", "/sessions/report", nil, 200, `"context":["domains/billing.md","clients/northwind.md"]`},
		// Refused before the session exists: one made without the knowledge it asked for only shows it in what it writes.
		{"POST", "/sessions", create("nope", "domains/does-not-exist.md"), 400, ""},
		{"GET", "/sessions/nope", nil, 404, ""},
		{"POST", "/sessions", create("esc", "../../../etc/passwd"), 400, ""},
		{"POST", "/sessions", create("esc", "/etc/passwd"), 400, ""},
		{"POST", "/sessions", create("esc", "sneaky.md"), 400, ""},
		{"POST", "/sessions", create("esc", ""), 400, ""},
		{"POST", "/sessions", create("dir", "domains"), 400, ""},
		{"POST", "/sessions", map[string]any{"name": "bare"}, 201, ""},
	}
	for _, e := range cases {
		h.expect(t, e)
	}
	got := claudeMD(h, "report")
	for _, want := range []string{"Invoices settle net-30", "Account code NW-77", "domains/billing.md"} {
		if !strings.Contains(got, want) {
			t.Errorf("CLAUDE.md is missing %q:\n%s", want, got)
		}
	}
	if got := claudeMD(h, "bare"); got != "" {
		t.Errorf("a session with no context got a CLAUDE.md:\n%s", got)
	}
}

// A cloned repository brings its own CLAUDE.md, which is the project's; and the directory outlives the
// session, because DELETE keeps the work, so a second write replaces the first.
func TestContextKeepsTheProjectsClaudeMDAndDoesNotStack(t *testing.T) {
	h := knowledge(t, map[string]string{"domains/a.md": "AAA", "domains/b.md": "BBB"})
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"CLAUDE.md": "# The project's own rules\nRun the tests."})
	for _, file := range []string{"domains/a.md", "domains/b.md"} {
		if err := h.writeContext(dir, []string{file}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	if strings.Count(string(got), contextStart) != 1 || strings.Contains(string(got), "AAA") ||
		!strings.Contains(string(got), "BBB") || !strings.Contains(string(got), "The project's own rules\nRun the tests.") {
		t.Errorf("CLAUDE.md, want the project's rules and one block holding only BBB:\n%s", got)
	}
}

// Context lives on disk and in the row, never in the server's memory or the conversation, so it survives
// both a restart and /clear.
func TestContextOutlivesTheConversation(t *testing.T) {
	h := knowledge(t, map[string]string{"domains/x.md": "The site code is AC-77."})
	writeSpec(t, h, "commands:\n  - name: /clear\n    effect: rotate-session\n")
	h.expect(t, exchange{"POST", "/sessions", map[string]any{"name": "keep", "context": []string{"domains/x.md"}}, 201, ""})
	before := claudeMD(h, "keep")

	h.expect(t, exchange{"POST", "/sessions/keep/command", map[string]any{"command": "/clear"}, 200, ""})

	got, _ := h.Store.Get("keep")
	if after := claudeMD(h, "keep"); after != before || !strings.Contains(after, "AC-77") {
		t.Errorf("CLAUDE.md before /clear:\n%s\nafter:\n%s", before, after)
	}
	if got == nil || len(got.Context) != 1 || got.Context[0] != "domains/x.md" {
		t.Errorf("the recorded context = %v", got)
	}
}
