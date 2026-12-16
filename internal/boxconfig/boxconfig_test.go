package boxconfig

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The allowlist is the only gate the API has: Claude Code reports is_error: false
// for a refused or unknown command, so these tests stand between a caller and a silent no-op.

// load writes yaml to a fresh cbx.yaml (none when empty) and loads it.
func load(t *testing.T, yaml string) (*Config, string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cbx.yaml")
	if yaml != "" {
		if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := Load(path)
	return cfg, path, err
}

func TestResolve(t *testing.T) {
	model := []Command{{Name: "/model", Effect: Forward, RequiresArgs: true}}
	compact := []Command{{Name: "/compact", Effect: Forward}}
	cases := []struct {
		commands []Command // nil: the shipped default, loaded from an absent file
		input    string
		want     string // effect; "" means refused
		errHas   string
	}{
		// Forwarded, /clear reports success and leaves the transcript intact. Measured.
		{nil, "/clear", RotateSession, ""},
		{model, "/definitely-not-declared", "", ""},
		// Bare /model only prints its usage.
		{model, "/model", "", ""},
		{model, "/model sonnet", Forward, ""},
		{compact, "  /compact  ", Forward, ""},
		{compact, "   ", "", ""},
		{[]Command{}, "/whatever", "", "cbx.yaml"}, // the refusal names the file to edit
	}
	for _, tc := range cases {
		cfg := &Config{Commands: tc.commands}
		if tc.commands == nil {
			var err error
			if cfg, _, err = load(t, ""); err != nil {
				t.Fatalf("Load on a missing file: %v", err)
			}
		}
		c, err := cfg.Resolve(tc.input)
		switch {
		case tc.want == "" && (err == nil || !strings.Contains(err.Error(), tc.errHas)):
			t.Errorf("Resolve(%q) over %v: err = %v, want a refusal containing %q", tc.input, tc.commands, err, tc.errHas)
		case tc.want != "" && (err != nil || c.Effect != tc.want):
			t.Errorf("Resolve(%q) over %v = %v, %v; want effect %q", tc.input, tc.commands, c, err, tc.want)
		}
	}
}

// A bad config must not degrade into an empty allowlist, nor silently become the default.
func TestMalformedConfigIsAnError(t *testing.T) {
	for _, yaml := range []string{
		"commands: [oh dear: [",
		"commands:\n  - name: /x\n    effect: teleport\n",
		"commands:\n  - effect: forward\n",
		"commands:\n  - name: model\n    effect: forward\n",
		"commands:\n  - name: /x\n    effect: forward\n  - name: /x\n    effect: forward\n",
	} {
		if _, err := Parse([]byte(yaml)); err == nil {
			t.Errorf("Parse accepted %q", yaml)
		}
		if _, _, err := load(t, yaml); err == nil {
			t.Errorf("Load accepted %q", yaml)
		}
	}
}

// A box provisioned as anyone but root gets a reporter role that protects nothing if the home is literal.
func TestTheShippedConfig(t *testing.T) {
	if s, err := Parse(Default()); err != nil || len(s.Commands) == 0 {
		t.Errorf("the shipped config: err = %v, commands = %v", err, s)
	}
	if strings.Contains(string(Default()), "//root/") {
		t.Error("cbx.example.yaml hardcodes /root; use ${HOME}")
	}
}

// The API rewrites the commands section; it must not take the roles with it.
func TestWritingCommandsLeavesRolesAlone(t *testing.T) {
	_, path, err := load(t, "version: 1\nroles:\n  reporter:\n    deny: [\"Write(//x/**)\"]\ncommands: []\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteCommands(path, []Command{{Name: "/compact", Effect: Forward}}); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := cfg.Role("reporter")
	if err != nil || !slices.Equal(r.Deny, []string{"Write(//x/**)"}) {
		t.Errorf("the role changed when the commands were rewritten: %v, %v", r, err)
	}
	if len(cfg.Commands) != 1 || cfg.Commands[0].Name != "/compact" {
		t.Errorf("the commands were not replaced: %v", cfg.Commands)
	}
}

func TestRoles(t *testing.T) {
	home, homeErr := os.UserHomeDir()
	cases := []struct {
		yaml, role string
		wantErr    bool
		denyHas    string // "": deny must be empty; else some rule contains it
	}{
		// Absent and empty differ, and the difference is the safe one: the defaults guard the box's own guide.
		{"version: 1\nroles:\n  unfinished: {}\n", "unfinished", false, ".claude"},
		{"version: 1\nroles:\n  trusted:\n    deny: []\n", "trusted", false, ""},
		{"version: 1\nroles:\n  known:\n    deny: []\n", "unknown", true, ""},
		{"version: 1\nroles:\n  known:\n    deny: []\n", "", true, ""},
		// Roles were called permissions first; an upgrade must not lock every caller out.
		{"version: 1\npermissions:\n  legacy:\n    deny: []\n", "legacy", false, ""},
		// The service runs as whoever was provisioned; a literal /root elsewhere denies nothing.
		{"version: 1\nroles:\n  reporter:\n    deny:\n      - \"Write(//${HOME}/.claude/**)\"\n", "reporter", false, "Write(//" + home + "/.claude/**)"},
	}
	for _, tc := range cases {
		if homeErr != nil && strings.Contains(tc.yaml, "${HOME}") {
			t.Log("no home directory; skipping", tc.role)
			continue
		}
		cfg, _, err := load(t, tc.yaml)
		if err != nil {
			t.Fatal(err)
		}
		r, err := cfg.Role(tc.role)
		if (err != nil) != tc.wantErr {
			t.Errorf("Role(%q) in %q: err = %v, want error %v", tc.role, tc.yaml, err, tc.wantErr)
		}
		if err != nil {
			continue
		}
		matches := slices.ContainsFunc(r.Deny, func(rule string) bool { return strings.Contains(rule, tc.denyHas) })
		placeholder := slices.ContainsFunc(r.Deny, func(rule string) bool { return strings.Contains(rule, "${HOME}") })
		if (tc.denyHas == "" && len(r.Deny) != 0) || (tc.denyHas != "" && !matches) || placeholder {
			t.Errorf("Role(%q) deny = %v, want a rule containing %q (none if empty) and no ${HOME}", tc.role, r.Deny, tc.denyHas)
		}
	}
}
