package api

// The box's env map: named entries written through the API into envars.yaml, listed by
// their variable names only, and taken whole by a session created with env_from, its
// values copied into that session's env at creation. The file itself is boxconfig's.

import (
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestTheEnvMapIsEditedThroughTheAPI(t *testing.T) {
	h := answering(t, answers("", "ok"))
	config, _ := os.ReadFile(h.ConfigPath)
	h.do("PUT", "/envs/kept", map[string]string{"API_URL": "https://kept.example.com"})
	before, _ := os.ReadFile(h.EnvarsPath)
	x := map[string]string{"API_URL": "x"}
	for _, e := range []exchange{
		{"PUT", "/envs/pre%20view", x, 400, ""},
		{"PUT", "/envs/" + strings.Repeat("p", 65), x, 400, ""},
		{"PUT", "/envs/stg", map[string]string{"api-url": "x"}, 400, ""},
		{"PUT", "/envs/stg", map[string]string{"API_URL": "x\nPATH=/tmp"}, 400, ""},
		{"PUT", "/envs/stg", `{"API_URL": 7}`, 400, ""},
		{"PUT", "/envs/stg", map[string]string{}, 400, ""},
		{"DELETE", "/envs/nowhere", nil, 404, ""},
	} {
		h.expect(t, e)
	}
	if after, _ := os.ReadFile(h.EnvarsPath); string(after) != string(before) {
		t.Errorf("a refused write changed envars.yaml:\n%s", after)
	}
	for _, e := range []exchange{
		{"PUT", "/envs/preview.1234", map[string]string{"API_URL": "https://api-1234.example.com", "TENANT_ID": "7"}, 0, ""},
		{"GET", "/envs", nil, 200, `"envs":{"kept":["API_URL"],"preview.1234":["API_URL","TENANT_ID"]}`},
		{"PUT", "/envs/stg", map[string]string{"API_URL": "https://old.example.com", "TENANT_ID": "7"}, 0, ""},
		{"PUT", "/envs/stg", map[string]string{"API_URL": "https://stg.example.com"}, 0, ""},
		{"DELETE", "/envs/preview.1234", nil, 0, ""},
		{"GET", "/envs", nil, 200, `"envs":{"kept":["API_URL"],"stg":["API_URL"]}`},
		{"GET", "/envs", nil, 200, "!example.com"},
	} {
		h.expect(t, e)
	}
	if after, _ := os.ReadFile(h.ConfigPath); string(after) != string(config) {
		t.Errorf("cbx.yaml changed:\n%s", after)
	}
}

func TestASessionFromAnEntryCarriesItsValuesToEveryTurn(t *testing.T) {
	entry := "API_URL=https://api-1234.example.com"
	tenant := map[string]string{"TENANT_ID": "12"}
	cases := []struct {
		own   map[string]string
		after exchange
		want  string
	}{
		{tenant, exchange{}, entry},
		{map[string]string{"TENANT_ID": "12", "API_URL": "https://mine.example.com"}, exchange{}, "API_URL=https://mine.example.com"},
		// Copied at creation: later edits to the entry do not reach the session.
		{tenant, exchange{"PUT", "/envs/preview.1234", map[string]string{"API_URL": "https://moved.example.com"}, 0, ""}, entry},
		{tenant, exchange{"DELETE", "/envs/preview.1234", nil, 0, ""}, entry},
	}
	for _, c := range cases {
		t.Setenv("HOME", t.TempDir())
		var calls claudeCalls
		h := answering(t, calls.echo("ok"))
		h.do("PUT", "/envs/preview.1234", map[string]string{"API_URL": "https://api-1234.example.com"})
		h.expect(t, exchange{"POST", "/sessions", map[string]any{"name": "from-entry", "env_from": "preview.1234", "env": c.own}, 201, ""})
		if c.after.method != "" {
			h.do(c.after.method, c.after.path, c.after.body)
		}
		h.expect(t, exchange{"POST", "/sessions/from-entry/query", ask, 0, ""})
		h.expect(t, exchange{"GET", "/sessions/from-entry", nil, 0, `"env":["API_URL","TENANT_ID"]`})
		if want := []string{c.want, "TENANT_ID=12"}; len(calls.env) != 1 || !slices.Equal(calls.env[0], want) {
			t.Errorf("own env %v, then %s %s: turns ran with %q, want %q", c.own, c.after.method, c.after.path, calls.env, want)
		}
	}
}

func TestCreateSessionFromAnEntryRefuses(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := answering(t, answers("", "ok"))
	cases := []struct {
		envars, from string
		code         int
		says         string
	}{
		{"", "nowhere", http.StatusBadRequest, "nowhere"},
		{"", "", http.StatusBadRequest, "env_from"},
		{"stg:\n  SECRET_TOKEN: x\n", "stg", http.StatusBadRequest, "SECRET_TOKEN"},
		{"stg: [not, a, map\n", "stg", http.StatusInternalServerError, "envars.yaml"},
	}
	for _, c := range cases {
		if err := os.WriteFile(h.EnvarsPath, []byte(c.envars), 0o600); err != nil {
			t.Fatal(err)
		}
		h.expect(t, exchange{"POST", "/sessions", map[string]any{"name": "refused-entry", "env_from": c.from}, c.code, c.says})
		h.expect(t, exchange{"GET", "/sessions/refused-entry", nil, 404, ""})
	}
}
