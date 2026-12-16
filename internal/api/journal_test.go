package api

// What cbx-api writes to its journal: each job's start and end, Claude's stderr, the end of Claude's output
// when a job fails, and one line per request. Never a prompt, an answer or a key.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vutran1710/claudebox/internal/claude"
	"github.com/vutran1710/claudebox/internal/store"
)

func TestTheJournal(t *testing.T) {
	const prompt, answer = "the-secret-prompt", "the-secret-answer"
	const warning = `[claude-code:unrecognized_model] {"model":"claude-sonnet-5-5"}`
	query := map[string]any{"prompt": prompt, "respond_within": "10s"}
	failing := func(context.Context, string, []string, []string, func([]byte), func([]byte)) ([]byte, error) {
		var out []string
		for i := 1; i <= 24; i++ {
			out = append(out, fmt.Sprintf("out %d", i))
		}
		return []byte(strings.Join(append(out, strings.Repeat("x", 500)), "\n")), errors.New("exit status 1")
	}
	warned := func(_ context.Context, _ string, _ []string, _ []string, _, stderr func([]byte)) ([]byte, error) {
		stderr([]byte(warning))
		return []byte(result("uuid-q", answer, 1)), nil
	}
	for _, tc := range []struct {
		name               string
		run                claude.Runner
		auth, method, path string
		body               any
		want               []string // "!" first: absent
	}{
		{"a finished job", answers("uuid-q", answer), "Bearer " + testKey, "POST", "/sessions/q/query", query, []string{
			`msg="job start" job=j_1 session=q fresh=false model="" effort="" claude=test-claude`,
			`msg="job end" job=j_1 status=done turns=1 wall=`,
		}},
		{"a failed job", failing, "Bearer " + testKey, "POST", "/sessions/q/query", query, []string{
			`msg="job end" job=j_1 status=failed turns=0 wall=`,
			`error="claude: exit status 1`,
			`msg="job output" job=j_1 line="out 6"`,
			`msg="job output" job=j_1 line=` + strings.Repeat("x", 300) + "…",
			`!line="out 5"`,
			`!` + strings.Repeat("x", 301),
		}},
		{"Claude's stderr", warned, "Bearer " + testKey, "POST", "/sessions/q/query", query, []string{
			`msg="claude stderr" job=j_1 line="[claude-code:unrecognized_model]`,
		}},
		{"a request", answers("uuid-q", answer), "Bearer " + testKey, "GET", "/sessions", nil, []string{
			`msg=request method=GET path=/sessions status=200 key=tester duration=`,
		}},
		{"a refused request", answers("uuid-q", answer), "Bearer cbx_live_wrong", "GET", "/sessions", nil, []string{
			`msg=request method=GET path=/sessions status=401 key="" duration=`,
		}},
		{"health checks stay quiet", answers("uuid-q", answer), "", "GET", "/healthz", nil, []string{
			`!msg=request`,
		}},
	} {
		h := answering(t, tc.run)
		h.headlessSession("q", "uuid-q", 1)
		h.send(tc.auth, tc.method, tc.path, tc.body)
		waitFor(t, 5*time.Second, func() bool { job, _ := h.Store.JobByID("j_1"); return job == nil || job.Status != store.Running })
		logged := h.journal.String()
		for _, w := range append(tc.want, "!"+prompt, "!"+answer, "!"+testKey) {
			if text, absent := strings.CutPrefix(w, "!"); strings.Contains(logged, text) == absent {
				t.Errorf("%s: %q in the journal = %v, want %v:\n%s", tc.name, text, absent, !absent, logged)
			}
		}
	}
}
