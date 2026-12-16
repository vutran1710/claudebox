package api

// A session's env: set once at creation from the names the caller's role permits, carried
// to every turn's claude process, and shown by name only; a query adds its role's query_env
// names for that turn alone, on top of the box's own env from its config. Storage is store_test.go's.

import (
	"net/http"
	"os"
	"reflect"
	"testing"
)

func withBoxEnv(t *testing.T, h *harness, env string) {
	t.Helper()
	if err := os.WriteFile(h.ConfigPath, []byte(testConfig+"env:\n"+env), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSessionEnvRequests(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := answering(t, answers("", "ok"))
	create := func(env map[string]string) map[string]any { return map[string]any{"name": "env-refused", "env": env} }
	for _, e := range []exchange{
		{"POST", "/sessions", create(map[string]string{"SECRET_TOKEN": "x"}), 400, ""},
		{"POST", "/sessions", create(map[string]string{"tenant-id": "12"}), 400, ""},
		{"POST", "/sessions", create(map[string]string{"TENANT_ID": "12\nPATH=/tmp"}), 400, ""},
		{"POST", "/sessions", create(map[string]string{"PATH": "/tmp", "IS_SANDBOX": "0"}), 400, ""},
		{"GET", "/sessions/env-refused", nil, 404, ""},
		{"POST", "/sessions", map[string]any{"name": "env-shown", "env": map[string]string{"TENANT_ID": "4242"}}, 201, ""},
		{"GET", "/sessions/env-shown", nil, 200, `"env":["TENANT_ID"]`},
		{"GET", "/sessions/env-shown", nil, 200, "!4242"},
	} {
		h.expect(t, e)
	}
}

func TestATurnsEnv(t *testing.T) {
	tenant := map[string]string{"TENANT_ID": "12"}
	userKey := map[string]string{"USER_KEY": "uk_1"}
	cases := []struct {
		box     string
		session map[string]string
		turns   []map[string]string
		code    int
		want    [][]string
	}{
		{"", map[string]string{"TENANT_ID": "12", "API_URL": "https://api.example.com"}, []map[string]string{nil, nil}, 200,
			[][]string{{"API_URL=https://api.example.com", "TENANT_ID=12"}, {"API_URL=https://api.example.com", "TENANT_ID=12"}}},
		{"", tenant, []map[string]string{userKey}, 200, [][]string{{"TENANT_ID=12", "USER_KEY=uk_1"}}},
		{"", tenant, []map[string]string{{"TENANT_ID": "13"}}, 400, nil},
		{"", tenant, []map[string]string{{"SECRET_TOKEN": "x"}}, 400, nil},
		{"", tenant, []map[string]string{userKey, nil}, 200, [][]string{{"TENANT_ID=12", "USER_KEY=uk_1"}, {"TENANT_ID=12"}}},
		{"  API_URL: http://127.0.0.1:8017\n", tenant, []map[string]string{nil}, 200,
			[][]string{{"API_URL=http://127.0.0.1:8017", "TENANT_ID=12"}}},
		{"  TENANT_ID: \"9\"\n", tenant, []map[string]string{nil}, 200, [][]string{{"TENANT_ID=12"}}},
		{"  API_URL: http://127.0.0.1:8017\n", tenant, []map[string]string{userKey}, 200,
			[][]string{{"API_URL=http://127.0.0.1:8017", "TENANT_ID=12", "USER_KEY=uk_1"}}},
	}
	for _, c := range cases {
		t.Setenv("HOME", t.TempDir())
		var calls claudeCalls
		h := answering(t, calls.echo("ok"))
		if c.box != "" {
			withBoxEnv(t, h, c.box)
		}
		h.expect(t, exchange{"POST", "/sessions", map[string]any{"name": "env", "env": c.session}, 201, ""})
		for _, env := range c.turns {
			h.expect(t, exchange{"POST", "/sessions/env/query", map[string]any{"prompt": "hi", "respond_within": "10s", "env": env}, c.code, ""})
		}
		sess, _ := h.Store.Get("env")
		if !reflect.DeepEqual(calls.env, c.want) || sess == nil || !reflect.DeepEqual(sess.Env, c.session) {
			t.Errorf("box %q, session %v, turns %v: ran with %q and kept %v, want %q", c.box, c.session, c.turns, calls.env, sess, c.want)
		}
	}
}

func TestTheBoxsEnvIsReadEachTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var calls claudeCalls
	h := answering(t, calls.echo("ok"))
	h.expect(t, exchange{"POST", "/sessions", map[string]any{"name": "env-reread"}, http.StatusCreated, ""})
	for _, url := range []string{"http://first", "http://second"} {
		withBoxEnv(t, h, "  API_URL: "+url+"\n")
		h.expect(t, exchange{"POST", "/sessions/env-reread/query", ask, 200, ""})
	}
	if want := [][]string{{"API_URL=http://first"}, {"API_URL=http://second"}}; !reflect.DeepEqual(calls.env, want) {
		t.Errorf("turns ran with %q, want %q", calls.env, want)
	}
}
