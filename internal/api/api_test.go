package api

// The shared harness, and the suites for keys, creating sessions and writing into them. These drive the
// real router against a real SQLite file with only Claude faked: the unique index that keeps one query per
// session is load-bearing, and a mock store would assert nothing about it.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vutran1710/claudebox/internal/claude"
	"github.com/vutran1710/claudebox/internal/store"
	"github.com/vutran1710/claudebox/internal/tmux"
)

const testKey = "cbx_live_test-key"

// testConfig grants the tester role everything, so a test asserting a refusal asserts it on purpose.
const testConfig = `
version: 1
roles:
  tester:
    deny: []
    session_env: [TENANT_ID, API_URL]
    query_env: [USER_KEY]
  restricted:
    deny: ["Write(//**)"]
commands:
  - name: /clear
    effect: rotate-session
  - name: /context
    effect: forward
`

// ask is a query body that waits long enough for any fake Claude to answer; atOnce returns the job at once.
var (
	ask    = map[string]any{"prompt": "hi", "respond_within": "10s"}
	atOnce = map[string]any{"prompt": "hi", "respond_within": 0}
)

type harness struct {
	*Server
	t       *testing.T
	dir     string
	journal *journal
}

// journal is what the server logged, readable while a job still writes to it.
type journal struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (j *journal) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.buf.Write(p)
}
func (j *journal) String() string { j.mu.Lock(); defer j.mu.Unlock(); return j.buf.String() }

// answering builds a server whose Claude returns whatever run says.
func answering(t *testing.T, run claude.Runner) *harness {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	configPath := filepath.Join(t.TempDir(), "cbx.yaml")
	if err := os.WriteFile(configPath, []byte(testConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	// The key is a row, so a test cannot grant itself something by constructing it.
	if _, err := st.AdoptKey("tester", testKey, "tester"); err != nil {
		t.Fatalf("register the test key: %v", err)
	}
	var n atomic.Int64
	home := t.TempDir()
	logged := &journal{}
	s := &Server{
		Log:           slog.New(slog.NewTextHandler(logged, nil)),
		ClaudeVersion: "test-claude",
		Store:         st,
		Claude:        claude.New().WithRunner(run),
		Tmux:          tmux.New().WithRunner(func(string) (string, error) { return "", fmt.Errorf("no tmux") }),
		ConfigPath:    configPath,
		EnvarsPath:    filepath.Join(t.TempDir(), "envars.yaml"),
		Home:          home,
		JobTTL:        time.Hour,
		Version:       "test",
		now:           time.Now,
		newID:         func() string { return fmt.Sprintf("j_%d", n.Add(1)) },
		cancels:       map[string]context.CancelFunc{},
	}
	return &harness{Server: s, t: t, dir: home, journal: logged}
}

// writeFiles writes each body at its path under root.
func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// install puts a skill where priming looks for it: priming refuses one that is not on the box.
func (h *harness) install(names ...string) {
	for _, n := range names {
		writeFiles(h.t, filepath.Join(h.dir, ".claude", "skills"), map[string]string{n + "/SKILL.md": "# " + n})
	}
}

// result is a captured Claude Code 2.1.236 payload with fields substituted.
func result(sessionID, answer string, turns int) string {
	b, _ := json.Marshal(map[string]any{
		"is_error": false, "subtype": "success", "type": "result",
		"num_turns": turns, "duration_ms": 12, "duration_api_ms": 10,
		"session_id": sessionID, "result": answer,
	})
	return string(b)
}

// send serves one request, with auth as its Authorization header when set.
func (h *harness) send(auth, method, path string, body any) *httptest.ResponseRecorder {
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, r)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.Handler().ServeHTTP(w, req)
	return w
}

func (h *harness) do(method, path string, body any) *httptest.ResponseRecorder {
	return h.send("Bearer "+testKey, method, path, body)
}

func (h *harness) json(w *httptest.ResponseRecorder) map[string]any {
	h.t.Helper()
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		h.t.Fatalf("response is not JSON (%d): %s", w.Code, w.Body.String())
	}
	return v
}

// refused is the code of a row that asserts only that the request did not succeed.
const refused = -1

// exchange is one request with the test key and what its response must show: code (0: any), and says in
// the body ("!" before it: never in the body).
type exchange struct {
	method, path string
	body         any
	code         int
	says         string
}

func (h *harness) expect(t *testing.T, e exchange) *httptest.ResponseRecorder {
	t.Helper()
	w := h.do(e.method, e.path, e.body)
	verify(t, fmt.Sprint(e.method, " ", e.path, " ", e.body), w, e.code, e.says)
	return w
}

func verify(t *testing.T, request string, w *httptest.ResponseRecorder, code int, says string) {
	t.Helper()
	if code == refused && w.Code == http.StatusOK || code > 0 && w.Code != code {
		t.Errorf("%s: code = %d, want %d: %s", request, w.Code, code, w.Body)
	}
	if text, absent := strings.CutPrefix(says, "!"); says != "" && strings.Contains(w.Body.String(), text) == absent {
		t.Errorf("%s: body %s, want %q present = %v", request, w.Body, text, !absent)
	}
}

// headlessSession records one directly, so tests do not depend on the create endpoint working.
func (h *harness) headlessSession(name, sessionID string, turns int) store.Session {
	h.t.Helper()
	dir := filepath.Join(h.t.TempDir(), name)
	os.MkdirAll(dir, 0o755)
	s := store.Session{Name: name, Dir: dir, Kind: store.Headless, ClaudeSessionID: sessionID, Turns: turns}
	if err := h.Store.Put(s); err != nil {
		h.t.Fatal(err)
	}
	return s
}

func answers(sessionID, answer string) claude.Runner {
	return func(context.Context, string, []string, []string, func([]byte), func([]byte)) ([]byte, error) {
		return []byte(result(sessionID, answer, 1)), nil
	}
}

// claudeCalls records the argv and env of every run of Claude.
type claudeCalls struct{ argv, env [][]string }

// echo answers as the conversation the argv names.
func (c *claudeCalls) echo(answer string) claude.Runner {
	return func(_ context.Context, _ string, args, env []string, _, _ func([]byte)) ([]byte, error) {
		c.argv, c.env = append(c.argv, args), append(c.env, env)
		id := ""
		for i, a := range args {
			if a == "--session-id" || a == "--resume" {
				id = args[i+1]
			}
		}
		return []byte(result(id, answer, 1)), nil
	}
}

// stalled is a harness whose session q answers only once release is called, at cleanup at the latest. Claude
// really stalls rather than a clock being faked: the behaviour is a race between a query and a deadline.
func stalled(t *testing.T, answer string) (*harness, func()) {
	ch := make(chan struct{})
	h := answering(t, func(ctx context.Context, _ string, _ []string, _ []string, _, _ func([]byte)) ([]byte, error) {
		select {
		case <-ch:
			return []byte(result("uuid-q", answer, 1)), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	release := sync.OnceFunc(func() { close(ch) })
	t.Cleanup(release)
	h.headlessSession("q", "uuid-q", 1)
	return h, release
}

// start sends session q a query that returns its job at once.
func (h *harness) start(t *testing.T) string {
	t.Helper()
	id, _ := h.json(h.expect(t, exchange{"POST", "/sessions/q/query", atOnce, http.StatusAccepted, ""}))["job"].(string)
	return id
}

func TestAuth(t *testing.T) {
	h := answering(t, answers("s", "hi"))
	h.headlessSession("guarded", "uuid-g", 1)
	// A role nobody defined is refused, not defaulted: the fallback is the boundary somebody meant to tighten.
	if _, err := h.Store.AdoptKey("stray", "cbx_live_stray", "no-such-role"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		auth, method, path string
		code               int
		says               string
	}{
		{"", "GET", "/healthz", 200, "!" + testKey},
		{"", "POST", "/auth/rotate", 401, ""},
		{"", "POST", "/sessions", 401, ""},
		{"", "GET", "/sessions", 401, ""},
		{"", "GET", "/sessions/x", 401, ""},
		{"", "DELETE", "/sessions/x", 401, ""},
		{"", "POST", "/sessions/x/query", 401, ""},
		{"", "POST", "/sessions/x/command", 401, ""},
		{"", "PUT", "/sessions/x/skills/y", 401, ""},
		{"", "PUT", "/sessions/x/instructions", 401, ""},
		{"", "GET", "/jobs/j_1", 401, ""},
		{"", "GET", "/jobs/j_1/events", 401, ""},
		{"", "DELETE", "/jobs/j_1", 401, ""},
		{"", "GET", "/openapi.json", 401, ""},
		{"", "GET", "/sessions/guarded/artifacts", 401, ""},
		{"", "GET", "/sessions/guarded/artifacts/a.txt", 401, ""},
		{"Bearer ", "GET", "/sessions", 401, ""},
		{"Bearer wrong", "GET", "/sessions", 401, ""},
		{"cbx_live_wrong", "GET", "/sessions", 401, ""},
		{"Basic " + testKey, "GET", "/sessions", 401, ""},
		{"Bearer cbx_live_stray", "GET", "/sessions", 403, "no-such-role"},
	}
	for _, c := range cases {
		verify(t, fmt.Sprintf("%q %s %s", c.auth, c.method, c.path), h.send(c.auth, c.method, c.path, "{}"), c.code, c.says)
	}
}

func TestRotateKeepsOnlyTheNewKey(t *testing.T) {
	h := answering(t, answers("s", "hi"))
	key, _ := h.json(h.expect(t, exchange{"POST", "/auth/rotate", nil, 200, ""}))["api_key"].(string)
	if key == "" || key == testKey {
		t.Fatalf("rotate returned %q", key)
	}
	// The old key dies at once: the reason to rotate is usually that it should already have stopped working.
	verify(t, "the old key", h.send("Bearer "+testKey, "GET", "/sessions", nil), 401, "")
	verify(t, "the new key", h.send("Bearer "+key, "GET", "/sessions", nil), 200, "")
}

func TestCreateSession(t *testing.T) {
	h := answering(t, answers("s", "hi"))
	accept := claude.AcceptEdits
	cases := []struct {
		body map[string]any
		code int
		says string
		// stored is the row's permission mode, system prompt, model and effort; zero: not checked.
		stored [4]string
	}{
		{map[string]any{"name": "api-work"}, 201, `"kind":"headless"`, [4]string{}},
		{map[string]any{"name": "pm", "permission_mode": accept}, 201, `"session_id":"`, [4]string{accept}},
		// The role decides the mode: a caller able to choose could choose the one that ignores every rule.
		{map[string]any{"name": "moded", "permission_mode": "bypassPermissions"}, 201, `"turns":0`, [4]string{accept}},
		// Set at creation and never after: Claude Code snapshots it on the conversation's first request.
		{map[string]any{"name": "sp", "system_prompt": "be terse"}, 201, "", [4]string{accept, "be terse"}},
		{map[string]any{"name": "me", "model": "opus[1m]", "effort": claude.XHigh}, 201, "", [4]string{accept, "", "opus[1m]", claude.XHigh}},
		{map[string]any{"name": ""}, 400, "", [4]string{}},
		{map[string]any{"name": "../escape"}, 400, "", [4]string{}},
		{map[string]any{"name": "has space"}, 400, "", [4]string{}},
		{map[string]any{"name": "-leading"}, 400, "", [4]string{}},
		{map[string]any{"name": strings.Repeat("x", 65)}, 400, "", [4]string{}},
		{map[string]any{"name": "dup"}, 201, "", [4]string{}},
		{map[string]any{"name": "dup"}, 409, "", [4]string{}},
		{map[string]any{"name": "ef0", "effort": claude.Low}, 201, "", [4]string{}},
		{map[string]any{"name": "ef1", "effort": claude.Max}, 201, "", [4]string{}},
		{map[string]any{"name": "ef2", "effort": ""}, 201, "", [4]string{}},
		{map[string]any{"name": "ef3", "effort": "extreme"}, 400, "", [4]string{}},
		{map[string]any{"name": "md0", "model": "--dangerously-skip-permissions"}, 400, "", [4]string{}},
		{map[string]any{"name": "md1", "model": "-p"}, 400, "", [4]string{}},
		{map[string]any{"name": "md2", "model": "opus --effort max"}, 400, "", [4]string{}},
		// Priming runs turns, and there is no safe default for how long to wait.
		{map[string]any{"name": "nowait", "skills": []string{"inline"}}, 400, "respond_within", [4]string{}},
		{map[string]any{"name": "sv0", "skills": []string{"../escape"}, "respond_within": "10s"}, 400, "", [4]string{}},
		{map[string]any{"name": "sv1", "skills": []string{"Has-Caps"}, "respond_within": "10s"}, 400, "", [4]string{}},
		{map[string]any{"name": "sv2", "skills": []string{"has space"}, "respond_within": "10s"}, 400, "", [4]string{}},
		{map[string]any{"name": "sv3", "skills": []string{"-lead"}, "respond_within": "10s"}, 400, "", [4]string{}},
		{map[string]any{"name": "sv4", "skills": []string{""}, "respond_within": "10s"}, 400, "", [4]string{}},
	}
	for _, c := range cases {
		h.expect(t, exchange{"POST", "/sessions", c.body, c.code, c.says})
		if c.stored == [4]string{} {
			continue
		}
		got, _ := h.Store.Get(c.body["name"].(string))
		if got == nil || [4]string{got.PermissionMode, got.SystemPrompt, got.Model, got.Effort} != c.stored {
			t.Errorf("%v: stored %+v, want %q", c.body, got, c.stored)
		}
	}
}

func TestInteractiveSessionsAreListedAndOnlyRead(t *testing.T) {
	h := answering(t, answers("s", "hi"))
	h.headlessSession("headless-one", "uuid-1", 0)
	h.Store.Put(store.Session{Name: "phone", Dir: "/workspace/phone", Kind: store.Interactive})
	for _, e := range []exchange{
		{"GET", "/sessions", nil, 200, `"kind":"headless"`},
		{"GET", "/sessions", nil, 200, `"kind":"interactive"`},
		{"POST", "/sessions/phone/query", map[string]any{"prompt": "hi", "respond_within": "1s"}, 409, "Remote Control"},
		{"POST", "/sessions/phone/command", map[string]any{"command": "/clear"}, 409, "Remote Control"},
		{"DELETE", "/sessions/phone", nil, 409, "Remote Control"},
		{"GET", "/sessions/phone", nil, 200, ""},
	} {
		h.expect(t, e)
	}
	if list, _ := h.json(h.do("GET", "/sessions", nil))["sessions"].([]any); len(list) != 2 {
		t.Errorf("listed %d sessions, want 2", len(list))
	}
}

func TestDeleteSessionRemovesTheTranscriptAndKeepsTheWork(t *testing.T) {
	h := answering(t, answers("s", "hi"))
	sess := h.headlessSession("gone", "uuid-gone", 1)
	transcript := claude.TranscriptPath(h.Home, sess.Dir, sess.ClaudeSessionID)
	writeFiles(t, "/", map[string]string{transcript: "{}\n", filepath.Join(sess.Dir, "work.txt"): "mine"})

	h.expect(t, exchange{"DELETE", "/sessions/gone", nil, 200, ""})

	if got, _ := h.Store.Get("gone"); got != nil {
		t.Error("the row survived")
	}
	if _, err := os.Stat(transcript); err == nil {
		t.Error("the transcript survived: closing a session must not leave its history readable")
	}
	if _, err := os.Stat(filepath.Join(sess.Dir, "work.txt")); err != nil {
		t.Error("deleting a session deleted the work")
	}
}

func TestSkillsAndInstructionsAreWrittenIntoTheSession(t *testing.T) {
	h := answering(t, answers("s", "hi"))
	sess := h.headlessSession("sk", "uuid-sk", 0)
	writeFiles(t, sess.Dir, map[string]string{"CLAUDE.md": "domain knowledge\n"})
	cases := []struct {
		path, body string
		code       int
		// file under the session directory must hold want afterwards; an empty want: must not exist.
		file, want string
	}{
		{"skills/my-skill", "---\nname: my-skill\n---\nbody\n", 200, ".claude/skills/my-skill/SKILL.md", "---\nname: my-skill\n---\nbody\n"},
		// Validated, not sanitised: quoting defends a shell and does nothing about "..".
		{"skills/..", "x", refused, "", ""},
		{"skills/..%2fx", "x", refused, "", ""},
		{"skills/a_b", "x", refused, "", ""},
		{"skills/UPPER", "x", refused, "", ""},
		{"skills/-lead", "x", refused, "", ""},
		{"skills/", "x", refused, "", ""},
		{"instructions", "first\n", 200, ".claude/CLAUDE.md", "first\n"},
		{"instructions", "second\n", 200, ".claude/CLAUDE.md", "second\n"},
		{"instructions", "", 200, ".claude/CLAUDE.md", ""},
		{"instructions", "", 200, "CLAUDE.md", "domain knowledge\n"},
	}
	for _, c := range cases {
		h.expect(t, exchange{"PUT", "/sessions/sk/" + c.path, c.body, c.code, ""})
		if c.file == "" {
			continue
		}
		got, err := os.ReadFile(filepath.Join(sess.Dir, c.file))
		if (err == nil) != (c.want != "") || string(got) != c.want {
			t.Errorf("PUT %s %q: %s holds %q (%v), want %q", c.path, c.body, c.file, got, err, c.want)
		}
	}
	h.expect(t, exchange{"PUT", "/sessions/nobody/instructions", "x", 404, ""})
}
