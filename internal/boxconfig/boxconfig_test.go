package boxconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The allowlist is the only gate the API has. Claude Code reports is_error: false
// for a command that does not exist and for one that refuses to run without a
// terminal, so nothing downstream can tell a refusal from a success — these
// tests are what stand between a caller and a silent no-op.

func TestTheCommandSpec(t *testing.T) {
	malformed := func(yaml string) func(t *testing.T) {
		return func(t *testing.T) {
			if _, err := Parse([]byte(yaml)); err == nil {
				t.Error("parsed without error — a bad config must not degrade into an empty allowlist")
			}
		}
	}
	cases := []struct {
		name  string
		check func(t *testing.T)
	}{
		{"the shipped default is valid", func(t *testing.T) {
			s, err := Parse(Default())
			if err != nil {
				t.Fatalf("the shipped config does not parse: %v", err)
			}
			if len(s.Commands) == 0 {
				t.Fatal("the shipped config declares no commands")
			}
		}},
		{"clear is never forwarded", func(t *testing.T) {
			s, err := Parse(Default())
			if err != nil {
				t.Fatal(err)
			}
			c, err := s.Resolve("/clear")
			if err != nil {
				t.Fatalf("/clear is not allowed by the shipped config: %v", err)
			}
			// Forwarded, /clear reports success, forks a new session id and leaves the
			// transcript intact. Measured, not assumed.
			if c.Effect != RotateSession {
				t.Errorf("/clear effect = %q, want %q — forwarding it does not clear anything", c.Effect, RotateSession)
			}
		}},
		{"a command not in the spec is refused", func(t *testing.T) {
			s := &Config{Commands: []Command{{Name: "/model", Effect: Forward}}}
			if _, err := s.Resolve("/definitely-not-declared"); err == nil {
				t.Fatal("an undeclared command was allowed — deny by default is the whole point")
			}
		}},
		{"requires args is enforced", func(t *testing.T) {
			s := &Config{Commands: []Command{{Name: "/model", Effect: Forward, RequiresArgs: true}}}
			if _, err := s.Resolve("/model"); err == nil {
				t.Error("bare /model was allowed — it only prints its usage and changes nothing")
			}
			if _, err := s.Resolve("/model sonnet"); err != nil {
				t.Errorf("/model sonnet was refused: %v", err)
			}
		}},
		{"resolve ignores surrounding whitespace", func(t *testing.T) {
			s := &Config{Commands: []Command{{Name: "/compact", Effect: Forward}}}
			if _, err := s.Resolve("  /compact  "); err != nil {
				t.Errorf("padded command was refused: %v", err)
			}
		}},
		{"an empty command is refused", func(t *testing.T) {
			s := &Config{Commands: []Command{{Name: "/compact", Effect: Forward}}}
			if _, err := s.Resolve("   "); err == nil {
				t.Error("an empty command was accepted")
			}
		}},
		{"a malformed spec is an error, not yaml", malformed("commands: [oh dear: [")},
		{"a malformed spec is an error, unknown effect", malformed("commands:\n  - name: /x\n    effect: teleport\n")},
		{"a malformed spec is an error, no name", malformed("commands:\n  - effect: forward\n")},
		{"a malformed spec is an error, name without a slash", malformed("commands:\n  - name: model\n    effect: forward\n")},
		{"a malformed spec is an error, declared twice", malformed("commands:\n  - name: /x\n    effect: forward\n  - name: /x\n    effect: forward\n")},
		{"load falls back to the default when absent", func(t *testing.T) {
			s, err := Load(filepath.Join(t.TempDir(), "nothing-here.yaml"))
			if err != nil {
				t.Fatalf("Load on a missing file: %v", err)
			}
			if _, err := s.Resolve("/clear"); err != nil {
				t.Errorf("the fallback spec does not allow /clear: %v", err)
			}
		}},
		{"load refuses a malformed file rather than falling back", func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "cbx.yaml")
			if err := os.WriteFile(p, []byte("commands: [broken: ["), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(p); err == nil {
				t.Error("a malformed config silently became the default — the operator's policy was replaced without saying so")
			}
		}},
		{"refusal names the file to edit", func(t *testing.T) {
			s := &Config{}
			_, err := s.Resolve("/whatever")
			if err == nil || !strings.Contains(err.Error(), "cbx.yaml") {
				t.Errorf("error %v does not say where to allow the command", err)
			}
		}},
		// The API rewrites the commands section. It must not be able to take the
		// roles with it — that is the whole reason keys are not in this file.
		{"writing commands leaves roles alone", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cbx.yaml")
			if err := os.WriteFile(path, []byte(
				"version: 1\nroles:\n  reporter:\n    deny: [\"Write(//x/**)\"]\ncommands: []\n"), 0o600); err != nil {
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
			if err != nil {
				t.Fatalf("the role was lost when the commands were rewritten: %v", err)
			}
			if len(r.Deny) != 1 || r.Deny[0] != "Write(//x/**)" {
				t.Errorf("the role's rules changed: %v", r.Deny)
			}
			if len(cfg.Commands) != 1 || cfg.Commands[0].Name != "/compact" {
				t.Errorf("the commands were not replaced: %v", cfg.Commands)
			}
		}},
		// The shipped config must not hardcode a home, or a box provisioned as
		// anyone but root gets a reporter role that protects nothing.
		{"the shipped config names no literal home", func(t *testing.T) {
			if strings.Contains(string(Default()), "//root/") {
				t.Error("cbx.example.yaml hardcodes /root; use ${HOME}")
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t)
		})
	}
}

func TestRoles(t *testing.T) {
	cases := []struct {
		name  string
		yaml  string
		check func(t *testing.T, cfg *Config)
	}{
		// Absent and empty mean different things, and the difference is the safe one.
		{"a role that says nothing about deny gets the defaults", "version: 1\nroles:\n  unfinished: {}\n", func(t *testing.T, cfg *Config) {
			r, err := cfg.Role("unfinished")
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Deny) == 0 {
				t.Fatal("an unfinished role came out unrestricted")
			}
			// The box's own guide is what these protect.
			var guards bool
			for _, rule := range r.Deny {
				if strings.Contains(rule, ".claude") {
					guards = true
				}
			}
			if !guards {
				t.Errorf("the defaults do not protect the box's own guide: %v", r.Deny)
			}
		}},
		{"an empty deny list means unrestricted", "version: 1\nroles:\n  trusted:\n    deny: []\n", func(t *testing.T, cfg *Config) {
			r, err := cfg.Role("trusted")
			if err != nil {
				t.Fatal(err)
			}
			// Written on purpose, so it is honoured on purpose.
			if len(r.Deny) != 0 {
				t.Errorf("deny: [] was overridden with %v", r.Deny)
			}
		}},
		{"a key for an undefined role is an error", "version: 1\nroles:\n  known:\n    deny: []\n", func(t *testing.T, cfg *Config) {
			if _, err := cfg.Role("unknown"); err == nil {
				t.Error("an undefined role resolved to something")
			}
			if _, err := cfg.Role(""); err == nil {
				t.Error("a key with no role resolved to something")
			}
		}},
		// Roles were called permissions first. A box configured then must keep
		// working, or an upgrade locks every caller out.
		{"the old spelling is still read", "version: 1\npermissions:\n  legacy:\n    deny: []\n", func(t *testing.T, cfg *Config) {
			if _, err := cfg.Role("legacy"); err != nil {
				t.Errorf("a role written under the old key was lost: %v", err)
			}
		}},
		// A deny rule has to name a real path, and the path is not knowable when the
		// file is written: the service runs as whoever was provisioned. A literal
		// /root on a box provisioned as someone else denies nothing at all.
		{"home expands to the user the server runs as", "version: 1\nroles:\n  reporter:\n    deny:\n      - \"Write(//${HOME}/.claude/**)\"\n", func(t *testing.T, cfg *Config) {
			role, err := cfg.Role("reporter")
			if err != nil {
				t.Fatal(err)
			}
			home, err := os.UserHomeDir()
			if err != nil {
				t.Skip("no home directory")
			}
			want := "Write(//" + home + "/.claude/**)"
			if role.Deny[0] != want {
				t.Errorf("deny[0] = %q, want %q", role.Deny[0], want)
			}
			if strings.Contains(role.Deny[0], "${HOME}") {
				t.Error("the placeholder reached Claude Code, which would deny a path that does not exist")
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte(tc.yaml))
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, cfg)
		})
	}
}
