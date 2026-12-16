package cbx

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/vutran1710/claudebox/internal/store"
	"github.com/vutran1710/claudebox/internal/tmux"
)

// These drive real tmux and a real database. cbx has no remote dependency, so
// its behaviour can be verified in full on a laptop.

// app returns an App over a fresh store and root, and a session name it kills on cleanup.
func app(t *testing.T) (*App, string, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	if _, err := tmux.Shell("command -v tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	var out, errb bytes.Buffer
	a := &App{
		Tmux:  tmux.New().WithCommand("sleep 300"),
		Store: st,
		Root:  t.TempDir(),
		Out:   &out, Err: &errb,
		// Nothing here runs Claude, so no URL will ever appear: keep the wait short.
		Timeout: 1 * time.Second,
	}
	n := fmt.Sprintf("cbxu-%d-%s", os.Getpid(), strings.ReplaceAll(t.Name(), "/", "-"))
	t.Cleanup(func() { a.Tmux.Kill(n) })
	return a, n, &out, &errb
}

func TestCommands(t *testing.T) {
	cases := []struct {
		name    string
		before  string // "": nothing; "running": New first; "crashed": New, then killed behind cbx's back
		op      string
		errHas  string   // "": op succeeds
		out     []string // patterns stdout must match; NAME is the session name
		stderr  string
		session string // "": unchecked; "live": running and recorded under Root; "gone": neither
	}{
		// A session with no URL is still usable, so New must not fail or roll back.
		{"new starts and records a session without a url", "", "new", "", []string{"name\tNAME"}, "no Remote Control URL", "live"},
		{"new refuses a duplicate name", "running", "new", "already running", nil, "", ""},
		// The store outliving the process is the reason it exists.
		{"list reports a killed session as stopped", "crashed", "list", "", []string{"NAME", "stopped"}, "", ""},
		{"kill stops and forgets", "running", "kill", "", nil, "", "gone"},
		{"resume on a stopped session says how to restart", "crashed", "resume", "cbx new", nil, "", ""},
		{"resume prints the attach command", "running", "resume", "", []string{"tmux attach -t NAME"}, "", ""},
		{"export rejects an unknown target", "", "export nonsense", "skills", nil, "", ""},
		{"export db has a header and the session", "running", "export db", "", []string{"^name\tdir\trepo\turl\tcreated\n", "NAME"}, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, n, out, errb := app(t)
			if tc.before != "" {
				a.New(n, "")
			}
			if tc.before == "crashed" {
				a.Tmux.Kill(n)
			}
			out.Reset()

			var err error
			switch tc.op {
			case "new":
				err = a.New(n, "")
			case "list":
				err = a.List()
			case "kill":
				err = a.Kill(n)
			case "resume":
				err = a.Resume(n)
			default:
				err = a.Export(strings.TrimPrefix(tc.op, "export "))
			}

			if (tc.errHas == "" && err != nil) || (tc.errHas != "" && (err == nil || !strings.Contains(err.Error(), tc.errHas))) {
				t.Fatalf("%s after %q: err = %v, want %q", tc.op, tc.before, err, tc.errHas)
			}
			for _, p := range tc.out {
				if !regexp.MustCompile(strings.ReplaceAll(p, "NAME", regexp.QuoteMeta(n))).MatchString(out.String()) {
					t.Errorf("%s: stdout does not match %q:\n%s", tc.op, p, out)
				}
			}
			if !strings.Contains(errb.String(), tc.stderr) {
				t.Errorf("%s: stderr lacks %q:\n%s", tc.op, tc.stderr, errb)
			}
			rec, _ := a.Store.Get(n)
			live := a.Tmux.Has(n) && rec != nil && rec.Dir == filepath.Join(a.Root, n)
			gone := !a.Tmux.Has(n) && rec == nil
			if (tc.session == "live" && !live) || (tc.session == "gone" && !gone) {
				t.Errorf("%s: running %v, record %+v; want %s", tc.op, a.Tmux.Has(n), rec, tc.session)
			}
		})
	}
}

// Nothing in cbx may block on input: its caller has no terminal.
func TestNoCommandReadsStdin(t *testing.T) {
	a, n, _, _ := app(t)
	r, w, _ := os.Pipe()
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old; w.Close() }()
	w.Close() // any read returns EOF immediately rather than hanging

	done := make(chan struct{})
	go func() {
		a.New(n, "")
		a.List()
		a.Resume(n)
		a.Export("skills")
		a.Kill(n)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(90 * time.Second):
		t.Fatal("a command blocked — cbx must never read stdin")
	}
}

// The rejection itself is tested in internal/workspace, which owns it; this asserts New refuses at the seam.
func TestNewWithAHostileRepoNeitherExecutesNorLitters(t *testing.T) {
	a, n, _, _ := app(t)
	canary := filepath.Join(t.TempDir(), "pwned")
	if err := a.New(n, "--upload-pack=touch "+canary); err == nil {
		t.Fatal("New accepted a repo value git would read as an option")
	}
	if _, err := os.Stat(canary); err == nil {
		t.Fatal("the payload executed")
	}
	if _, err := os.Stat(filepath.Join(a.Root, n)); err == nil {
		t.Error("a project directory was left behind after the failure")
	}
}
