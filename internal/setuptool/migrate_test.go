package setuptool

// Tests for choosing what of a Claude configuration directory travels to a box:
// the directory a caller names and the filter over it. Uploading needs a box.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func claudeDir(t *testing.T, entries map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range entries {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// plan returns the regular files Plan selected per entry, walking each
// directory the way the upload does, and the reason each dropped entry was dropped.
func plan(t *testing.T, dir string, only []string) (map[string]int, map[string]string) {
	t.Helper()
	entries, dropped, err := Plan(dir, only)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	counts, drops := map[string]int{}, map[string]string{}
	for _, e := range entries {
		counts[e.Rel] = 1
		if e.IsDir {
			counts[e.Rel] = 0
			filepath.Walk(e.Local, func(p string, i os.FileInfo, err error) error {
				if err != nil || i.IsDir() {
					return err
				}
				if target, err := os.Stat(p); err == nil && target.Mode().IsRegular() {
					counts[e.Rel]++
				}
				return nil
			})
		}
	}
	for _, d := range dropped {
		drops[d.Path] = d.Reason
	}
	return counts, drops
}

func TestDefaultFilter(t *testing.T) {
	// rules/ once missing meant a box got skills without the rules governing them
	for _, want := range []string{"skills", "agents", "rules", "settings.json"} {
		if !slices.Contains(DefaultFilter, want) {
			t.Errorf("DefaultFilter does not carry %q", want)
		}
	}
	// caches and transcripts are enormous or about this machine; plugins travel as their manifest
	for _, unwanted := range []string{"projects", "cache", "history.jsonl", "shell-snapshots", "plugins"} {
		if slices.Contains(DefaultFilter, unwanted) {
			t.Errorf("DefaultFilter carries %q", unwanted)
		}
	}
}

func TestPlanFilter(t *testing.T) {
	full := map[string]string{"skills/a/SKILL.md": "a", "rules/one.md": "1", "agents/x.md": "x", "projects/huge.log": "noise"}
	skills := map[string]string{"skills/a/SKILL.md": "a"}
	cases := []struct {
		name    string
		entries map[string]string
		only    []string
		want    map[string]int
		none    []string // not selected
		dropped []string
	}{
		{"only what is named", full, []string{"skills", "rules"},
			map[string]int{"skills": 1, "rules": 1}, []string{"agents", "projects"}, nil},
		{"an empty filter uses the default", full, nil, map[string]int{"skills": 1, "rules": 1}, []string{"projects"}, nil},
		{"an absent entry is reported", skills, []string{"skills", "does-not-exist"}, nil, nil, []string{"does-not-exist"}},
		{"escape to a file outside", skills, []string{"../../etc/passwd"}, nil, nil, []string{"../../etc/passwd"}},
		{"escape to the parent", skills, []string{".."}, nil, nil, []string{".."}},
		{"escape through an entry", skills, []string{"skills/../../outside"}, nil, nil, []string{"skills/../../outside"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			counts, drops := plan(t, claudeDir(t, c.entries), c.only)
			for rel, n := range c.want {
				if counts[rel] != n {
					t.Errorf("filter %q: %s has %d files, want %d (%v)", c.only, rel, counts[rel], n, counts)
				}
			}
			for _, rel := range c.none {
				if _, ok := counts[rel]; ok {
					t.Errorf("filter %q copied %s", c.only, rel)
				}
			}
			for _, rel := range c.dropped {
				if _, ok := drops[rel]; !ok {
					t.Errorf("filter %q: %s was not reported as dropped (%v)", c.only, rel, drops)
				}
			}
		})
	}
}

// A configuration directory linking into a dotfiles repository once arrived
// empty and was reported as copied.
func TestPlanFollowsSymlinks(t *testing.T) {
	real := claudeDir(t, map[string]string{"one.md": "1", "two.md": "2"})
	dir := claudeDir(t, nil)
	if err := os.MkdirAll(filepath.Join(dir, "rules"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one.md", "two.md"} {
		if err := os.Symlink(filepath.Join(real, name), filepath.Join(dir, "rules", name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	if counts, _ := plan(t, dir, []string{"rules"}); counts["rules"] != 2 {
		t.Errorf("counted %d files, want 2 — symlinked config did not travel", counts["rules"])
	}
}

func TestPlanRefuses(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// No default: ~/.claude would copy the operator's own config onto a shared box unasked.
	for dir, msg := range map[string]string{filepath.Join(t.TempDir(), "nope"): "", file: "", "": "--path"} {
		if _, _, err := Plan(dir, nil); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("Plan(%q) err = %v, want a refusal mentioning %q", dir, err, msg)
		}
	}
}
