package workspace

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

// Quoting is not argv-safety: a shell-quoted value is one argv element, and that
// element can still be an option. `git clone --upload-pack=<cmd>` executes <cmd>.
// Repo resolution lives only here; a second copy is how an earlier design shipped
// a command injection in one package that the others did not have.

func TestRepoURL(t *testing.T) {
	for in, want := range map[string]string{ // want "": refused
		"--upload-pack=touch /tmp/pwned":    "",
		"-u/tmp/x":                          "",
		"--help":                            "",
		"owner/repo; touch /tmp/pwned":      "",
		"owner repo":                        "",
		"not-a-repo":                        "",
		"a/b/c":                             "",
		"":                                  "",
		"owner/repo":                        "https://github.com/owner/repo.git",
		"my-org/my.repo_v2":                 "https://github.com/my-org/my.repo_v2.git",
		"https://github.com/o/r.git":        "https://github.com/o/r.git",
		"git@github.com:o/r.git":            "git@github.com:o/r.git",
		"https://gitlab.com/group/proj.git": "https://gitlab.com/group/proj.git",
	} {
		if got, err := RepoURL(in); (want == "" && err == nil) || (want != "" && (err != nil || got != want)) {
			t.Errorf("RepoURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestPrepare(t *testing.T) {
	cases := []struct {
		repo     string // CANARY is a path the payload would create
		existing string // "": no directory; "empty"; "work": holds someone's file
		wantErr  bool
	}{
		{"--upload-pack=touch CANARY", "", true},
		{"", "", false},
		{"", "empty", false},
		// Cloning into a non-empty directory would bury someone's work.
		{"owner/repo", "work", true},
	}
	for _, tc := range cases {
		dir := filepath.Join(t.TempDir(), "proj")
		canary := filepath.Join(t.TempDir(), "pwned")
		if tc.existing != "" {
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if tc.existing == "work" {
			if err := os.WriteFile(filepath.Join(dir, "work.txt"), []byte("mine"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		err := Prepare(dir, strings.ReplaceAll(tc.repo, "CANARY", canary))
		if (err != nil) != tc.wantErr {
			t.Errorf("Prepare(%q) into %q dir: err = %v, want error %v", tc.repo, tc.existing, err, tc.wantErr)
		}
		if _, err := os.Stat(canary); err == nil {
			t.Errorf("Prepare(%q): the payload executed", tc.repo)
		}
		// A failure leaves no half-made directory; a success leaves a directory.
		if info, err := os.Stat(dir); (err == nil && info.IsDir()) != (tc.existing != "" || !tc.wantErr) {
			t.Errorf("Prepare(%q) into %q dir: directory after = %v, %v", tc.repo, tc.existing, info, err)
		}
	}
}

// A box runs its sessions as the user it was provisioned with, so project
// directories must live where that user can write: a directory that merely
// exists looks fine to Stat and refuses every write afterwards.
func home(t *testing.T) string {
	h := t.TempDir()
	t.Setenv("HOME", h)
	return h
}

// Pins the decision, so nobody reintroduces /workspace as an optimisation:
// the session user does not own a directory at the filesystem root.
func TestRootIsTheUsersWorkspace(t *testing.T) {
	h := home(t)
	if _, err := os.Stat("/workspace"); err == nil {
		t.Log("/workspace exists on this machine, which is the case worth checking")
	}
	if got, want := Root(), filepath.Join(h, "workspace"); got != want {
		t.Errorf("Root() = %q, want %q", got, want)
	}
}

func TestEnsureMakesAUsableWorkspace(t *testing.T) {
	h := home(t)
	got, err := Ensure()
	if err != nil {
		t.Fatalf("Ensure(): %v", err)
	}
	if want := filepath.Join(h, "workspace"); got != want {
		t.Errorf("Ensure() = %q, want %q", got, want)
	}
	dir := filepath.Join(got, "a-project")
	if err := Prepare(dir, ""); err != nil {
		t.Fatalf("Prepare under %s: %v", got, err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Errorf("the project directory is not there: %v", err)
	}
}

// There is no fallback: everything cbx owns lives in this home, so a second
// location would only move the failure somewhere harder to see.
func TestEnsureRefusesAWorkspaceItCannotWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through any mode")
	}
	locked := filepath.Join(home(t), "workspace")
	if err := os.Mkdir(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })

	got, err := Ensure()
	if err == nil {
		t.Fatalf("Ensure() returned %q for a directory it cannot write", got)
	}
	// The fix is to chown the directory or run as its owner, so the message names both.
	if !strings.Contains(err.Error(), locked) {
		t.Errorf("the error does not name the directory: %v", err)
	}
	if u, uerr := user.Current(); uerr == nil && !strings.Contains(err.Error(), u.Username) {
		t.Errorf("the error does not name the user: %v", err)
	}
}
