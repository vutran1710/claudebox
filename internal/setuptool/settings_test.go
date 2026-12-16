package setuptool

// Tests for rewriting a settings.json so it works on a box: hooks whose binary
// is missing are dropped and the operator's home becomes the box's.

import (
	"strings"
	"testing"
)

// The shape of a real settings.json: a hook tested as `tool --repo "/x"` passed,
// then fired on every edit on the box, because the real thing is compound and
// quote-terminated.
const realWorldSettings = `{
  "hooks": {
    "PostToolUse": [{"matcher":"Edit|Write|Bash","hooks":[{"type":"command",
      "command":"cat >/dev/null || true; git rev-parse --git-dir >/dev/null 2>&1 && code-review-graph update --skip-flows --repo \"/Users/vutran\" || true"}]}],
    "SessionStart": [{"matcher":"","hooks":[{"type":"command",
      "command":"cat >/dev/null || true; git rev-parse --git-dir >/dev/null 2>&1 && code-review-graph status --repo \"/Users/vutran\" || echo 'Not a git repo'"}]}]
  },
  "statusLine": {"type":"command","command":"sh /Users/vutran/.claude/statusline-command.sh"},
  "theme": "dark",
  "enabledPlugins": {"vercel@official": true}
}`

func present(string) bool { return true }
func absent(bin string) bool {
	return bin != "code-review-graph" && bin != "/Users/vutran/.claude/statusline-command.sh"
}

func TestPortableSettings(t *testing.T) {
	cases := []struct {
		name, in, local string
		exists          func(string) bool
		has, lacks      []string
		minDrops        int
		noDrops, err    bool
	}{
		{"hooks with a missing binary are dropped, the rest kept", realWorldSettings, "/Users/vutran", absent,
			[]string{`"theme"`, `"dark"`, `"enabledPlugins"`}, []string{"code-review-graph"}, 2, false, false},
		// nothing on the box may still reference the operator's home
		{"no local paths survive", realWorldSettings, "/Users/vutran", present,
			[]string{"/root"}, []string{"/Users/vutran"}, 0, false, false},
		// the path ends at a quote, not a slash
		{"a quote-terminated path is rewritten",
			`{"hooks":{"E":[{"matcher":"","hooks":[{"type":"command","command":"tool --repo \"/Users/vutran\""}]}]}}`,
			"/Users/vutran", present, []string{`--repo \"/root`}, nil, 0, false, false},
		{"a short home does not rewrite a longer one", `{"statusLine":{"command":"sh /Users/vutran/x.sh"}}`,
			"/Users/vu", present, nil, []string{"/roottran"}, 0, false, false},
		{"a home inside another path is left alone", `{"statusLine":{"command":"sh /mnt/home/pi/backup/x.sh"}}`,
			"/home/pi", present, nil, []string{"/mnt/root/backup"}, 0, false, false},
		{"builtins do not cause a drop",
			`{"hooks":{"E":[{"matcher":"","hooks":[{"type":"command","command":"echo hi; true"}]}]}}`,
			"/Users/x", func(string) bool { return false }, []string{"echo hi"}, nil, 0, true, false},
		{"malformed settings is an error", "{not json", "/a", present, nil, nil, 0, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, dropped, err := PortableSettings([]byte(c.in), c.local, "/root", c.exists)
			if (err != nil) != c.err {
				t.Fatalf("err = %v, want error: %v", err, c.err)
			}
			for _, want := range c.has {
				if !strings.Contains(string(out), want) {
					t.Errorf("missing %q:\n%s", want, out)
				}
			}
			for _, unwanted := range c.lacks {
				if strings.Contains(string(out), unwanted) {
					t.Errorf("carries %q:\n%s", unwanted, out)
				}
			}
			if len(dropped) < c.minDrops || (c.noDrops && len(dropped) != 0) {
				t.Errorf("dropped = %v, want at least %d (none: %v)", dropped, c.minDrops, c.noDrops)
			}
		})
	}
}
