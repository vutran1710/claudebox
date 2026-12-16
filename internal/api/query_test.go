package api

// Queries and their jobs: the respond_within window, what a turn does to the session's conversation, the
// flags a turn reaches Claude with, and the slash-command spec.

import (
	"context"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vutran1710/claudebox/internal/boxconfig"
	"github.com/vutran1710/claudebox/internal/claude"
	"github.com/vutran1710/claudebox/internal/store"
)

func TestQueryRequests(t *testing.T) {
	h := answering(t, answers("uuid-q", "the answer"))
	h.headlessSession("q", "uuid-q", 1)
	within := func(v any) map[string]any { return map[string]any{"prompt": "hi", "respond_within": v} }
	cases := []exchange{
		{"POST", "/sessions/q/query", ask, 200, `"answer":"the answer"`},
		{"DELETE", "/jobs/j_1", nil, 200, ""},
		{"GET", "/jobs/j_1", nil, 404, ""},
		{"GET", "/jobs/j_1/events", nil, 404, ""},
		{"POST", "/sessions/q/query", ask, 200, `"session_id":"uuid-q"`},
		{"GET", "/jobs/j_nope", nil, 404, ""},
		// Already gone is the outcome the caller asked for.
		{"DELETE", "/jobs/j_never", nil, 200, ""},
		{"POST", "/sessions/q/query", map[string]any{"prompt": "hi"}, 400, "respond_within"},
		{"POST", "/sessions/q/query", within(90), 200, ""},
		{"POST", "/sessions/q/query", within("90"), 200, ""},
		{"POST", "/sessions/q/query", within("90s"), 200, ""},
		{"POST", "/sessions/q/query", within("1m30s"), 200, ""},
		{"POST", "/sessions/q/query", within(90.0), 200, ""},
		// A silent clamp would do something other than what was asked.
		{"POST", "/sessions/q/query", within("20m"), 400, MaxRespondWithin.String()},
		{"POST", "/sessions/q/query", within("soon"), 400, ""},
		{"POST", "/sessions/q/query", within("-5s"), 400, ""},
		{"POST", "/sessions/q/query", within(true), 400, ""},
	}
	for _, e := range cases {
		h.expect(t, e)
	}
	if job, _ := h.Store.RunningJob("q"); job != nil {
		t.Error("a refused request still started a query")
	}
}

func TestAQueryHoldsItsSessionUntilItEnds(t *testing.T) {
	h, _ := stalled(t, "never")
	began := time.Now()
	first := h.start(t)
	if elapsed := time.Since(began); elapsed > 2*time.Second || first == "" {
		t.Errorf("a zero window waited %s and returned job %q", elapsed, first)
	}
	// Two --resume processes would interleave turns.
	h.expect(t, exchange{"POST", "/sessions/q/query", atOnce, http.StatusConflict, ""})
	h.expect(t, exchange{"DELETE", "/jobs/" + first, nil, 200, ""})
	// Cancelling frees the session: a killed claude -p leaves a transcript --resume continues from.
	second := h.start(t)
	h.expect(t, exchange{"DELETE", "/sessions/q", nil, 200, ""})
	for _, id := range []string{first, second} {
		if job, _ := h.Store.JobByID(id); job == nil || job.Status != store.Cancelled {
			t.Errorf("job %s = %v, want cancelled", id, job)
		}
	}
}

func TestAJobOutlivesItsWindow(t *testing.T) {
	h, release := stalled(t, "eventually")
	w := h.expect(t, exchange{"POST", "/sessions/q/query", map[string]any{"prompt": "hi", "respond_within": "100ms"}, http.StatusAccepted, ""})
	id, _ := h.json(w)["job"].(string)
	h.expect(t, exchange{"GET", "/jobs/" + id, nil, 200, `"status":"running"`})
	// The window closing does not stop the work: the reason the field is not called "timeout".
	release()
	waitFor(t, 5*time.Second, func() bool { job, _ := h.Store.JobByID(id); return job != nil && job.Status != store.Running })
	h.expect(t, exchange{"GET", "/jobs/" + id, nil, 200, `"status":"done"`})
	h.expect(t, exchange{"GET", "/jobs/" + id, nil, 200, `"answer":"eventually"`})
}

func TestAJobLongPollWaitsForTheAnswer(t *testing.T) {
	h, release := stalled(t, "waited for")
	id := h.start(t)
	time.AfterFunc(300*time.Millisecond, release)
	h.expect(t, exchange{"GET", "/jobs/" + id + "?respond_within=5s", nil, 200, `"answer":"waited for"`})
}

func TestTurns(t *testing.T) {
	cases := []struct {
		turns int
		reply string
		code  int
		says  string
		argv  string
		after int
	}{
		{0, result("uuid-q", "hi", 1), 200, "", "--session-id uuid-q", 1},
		// Handled locally: counting it would make the next query resume a conversation that is not there.
		{0, result("uuid-q", "", 0), 0, "", "", 0},
		// Measured: a locally handled command reports success while forking a new conversation id.
		{1, result("918dc472-somewhere-else", "", 0), refused, "did not apply", "", 1},
	}
	for _, c := range cases {
		var argv string
		h := answering(t, func(_ context.Context, _ string, args []string, _ []string, _, _ func([]byte)) ([]byte, error) {
			argv = strings.Join(args, " ")
			return []byte(c.reply), nil
		})
		h.headlessSession("q", "uuid-q", c.turns)
		h.expect(t, exchange{"POST", "/sessions/q/query", ask, c.code, c.says})
		got, _ := h.Store.Get("q")
		if !strings.Contains(argv, c.argv) || got == nil || got.Turns != c.after {
			t.Errorf("turns %d, reply %s: argv %q, session %+v; want argv with %q and turns %d", c.turns, c.reply, argv, got, c.argv, c.after)
		}
	}
}

func TestSessionSettingsReachClaude(t *testing.T) {
	high := map[string]any{"effort": claude.High}
	cases := []struct {
		session map[string]any
		path    string
		body    map[string]any
		code    int
		says    string
		has     []string
		lacks   string
	}{
		{map[string]any{"system_prompt": "be terse"}, "query", ask, 200, "", []string{"--append-system-prompt be terse"}, ""},
		{map[string]any{"model": "sonnet", "effort": claude.High}, "query", ask, 200, "", []string{"--model sonnet", "--effort high"}, ""},
		// A conversation can hold turns worth different amounts, so a turn's effort overrides the session's.
		{high, "query", map[string]any{"prompt": "hi", "respond_within": "10s", "effort": claude.Low}, 200, "", []string{"--effort low"}, "--effort high"},
		{high, "query", ask, 200, "", []string{"--effort high"}, ""},
		// The override is a query's only: a declared slash command is the box's own.
		{high, "command", map[string]any{"command": "/context", "respond_within": "10s", "effort": claude.Low}, 200, "", []string{"--effort high"}, ""},
		{high, "query", map[string]any{"prompt": "hi", "respond_within": "10s", "effort": "turbo"}, 400, "not one of", nil, ""},
	}
	for _, c := range cases {
		var calls claudeCalls
		h := answering(t, calls.echo("ok"))
		h.expect(t, exchange{"POST", "/sessions", map[string]any{"name": "s", "system_prompt": c.session["system_prompt"],
			"model": c.session["model"], "effort": c.session["effort"]}, 201, ""})
		h.expect(t, exchange{"POST", "/sessions/s/" + c.path, c.body, c.code, c.says})
		argv := strings.Join(slices.Concat(calls.argv...), " ")
		missing := slices.ContainsFunc(c.has, func(f string) bool { return !strings.Contains(argv, f) })
		if missing || c.lacks != "" && strings.Contains(argv, c.lacks) || c.code != 200 && len(calls.argv) != 0 {
			t.Errorf("session %v, %s %v: argv %q, want %q and not %q", c.session, c.path, c.body, argv, c.has, c.lacks)
		}
	}
}

// writeSpec replaces the commands section, keeping a role: without one nobody is authorised and every test
// would 403 for the wrong reason.
func writeSpec(t *testing.T, h *harness, commands string) {
	t.Helper()
	body := "version: 1\nroles:\n  tester:\n    deny: []\n" + commands
	if err := os.WriteFile(h.ConfigPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSlashCommandSpec(t *testing.T) {
	h := answering(t, answers("uuid-q", "ok"))
	h.headlessSession("q", "uuid-q", 1)
	compact := "commands:\n  - name: /compact\n    effect: forward\n"
	cases := []struct {
		spec, command string
		code          int
	}{
		{compact, "/definitely-not-allowed", 400},
		{"commands:\n  - name: /model\n    effect: forward\n    requires_args: true\n", "/context", 400},
		{"commands:\n  - name: /model\n    effect: forward\n    requires_args: true\n", "/model sonnet", 200},
		// Falling back to the default would be a policy nobody chose.
		{"commands: [broken: [", "/clear", refused},
		// Read per request: allowing a command is an edit, not a release.
		{compact, "/context", 400},
		{"commands:\n  - name: /context\n    effect: forward\n", "/context", 200},
	}
	for _, c := range cases {
		writeSpec(t, h, c.spec)
		h.expect(t, exchange{"POST", "/sessions/q/command", map[string]any{"command": c.command, "respond_within": "5s"}, c.code, ""})
	}
	spec, err := boxconfig.Parse(boxconfig.Default())
	if err != nil {
		t.Fatal(err)
	}
	if c, err := spec.Resolve("/clear"); err != nil || c.Effect != boxconfig.RotateSession {
		t.Errorf("the shipped spec's /clear = %v, %v", c, err)
	}
}

func TestClearRotatesTheConversation(t *testing.T) {
	var calls claudeCalls
	h := answering(t, calls.echo(""))
	h.headlessSession("q", "uuid-before", 4)
	writeSpec(t, h, "commands:\n  - name: /clear\n    effect: rotate-session\n")

	h.expect(t, exchange{"POST", "/sessions/q/command", map[string]any{"command": "/clear"}, 200, ""})

	// Measured: forwarded to Claude, /clear reports success and clears nothing.
	got, _ := h.Store.Get("q")
	if len(calls.argv) != 0 || got == nil || got.ClaudeSessionID == "uuid-before" || got.Turns != 0 {
		t.Errorf("ran Claude %d times; session %+v, want a new conversation at turns 0", len(calls.argv), got)
	}
}
