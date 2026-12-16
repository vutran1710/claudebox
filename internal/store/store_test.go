package store

import (
	"maps"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

var now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// fresh opens a new database whose clock reads the returned time, which starts
// at now; a test moves time on by assigning to it.
func fresh(t *testing.T) (*Store, *time.Time) {
	clock := now
	return open(t, filepath.Join(t.TempDir(), "s.db")).WithClock(func() time.Time { return clock }), &clock
}

// The Remote Control URL is the reason this store exists: restarting the tmux
// server once lost a live session's URL because nothing had recorded it.
func TestPutThenGetRoundTrips(t *testing.T) {
	s, _ := fresh(t)
	want := Session{Name: "master", Dir: "/workspace/master", Repo: "owner/repo",
		RCURL: "https://claude.ai/code/session_x", CreatedAt: time.Unix(1700000000, 0),
		Env: map[string]string{"TENANT_ID": "12"}}
	if err := s.Put(want); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := s.Get("master")
	if err != nil || got == nil {
		t.Fatalf("Get: %v, %v", got, err)
	}
	if got.Dir != want.Dir || got.Repo != want.Repo || got.RCURL != want.RCURL || !maps.Equal(got.Env, want.Env) || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("got %+v, want %+v", *got, want)
	}
}

func TestHeadlessSessionFieldsRoundTrip(t *testing.T) {
	s, _ := fresh(t)
	want := Session{Name: "api-work", Dir: "/workspace/api-work", Kind: Headless,
		ClaudeSessionID: "11111111-1111-1111-1111-111111111111",
		SystemPrompt:    "be terse", PermissionMode: "bypassPermissions", Turns: 3}
	if err := s.Put(want); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get("api-work")
	if got == nil || got.Kind != Headless || got.ClaudeSessionID != want.ClaudeSessionID ||
		got.SystemPrompt != want.SystemPrompt || got.PermissionMode != want.PermissionMode || got.Turns != 3 {
		t.Errorf("round trip lost fields: %+v", got)
	}
}

func TestGetMissingIsNotAnError(t *testing.T) {
	s, _ := fresh(t)
	if got, err := s.Get("nope"); err != nil || got != nil {
		t.Errorf("Get(absent) = %+v, %v; want nil, nil", got, err)
	}
}

// A killed name gets reused; the new row must win rather than collide.
func TestPutReplacesAnEarlierRowWithTheSameName(t *testing.T) {
	s, _ := fresh(t)
	s.Put(Session{Name: "app", Dir: "/old", RCURL: "old"})
	if err := s.Put(Session{Name: "app", Dir: "/new", RCURL: "new"}); err != nil {
		t.Fatalf("second Put: %v", err)
	}
	got, _ := s.Get("app")
	all, _ := s.List()
	if got.Dir != "/new" || got.RCURL != "new" || len(all) != 1 {
		t.Errorf("got %+v among %d rows, want only the second row", *got, len(all))
	}
}

func TestListIsOldestFirst(t *testing.T) {
	s, _ := fresh(t)
	s.Put(Session{Name: "second", Dir: "/b", CreatedAt: time.Unix(2000, 0)})
	s.Put(Session{Name: "first", Dir: "/a", CreatedAt: time.Unix(1000, 0)})
	got, err := s.List()
	if err != nil || len(got) != 2 || got[0].Name != "first" || got[1].Name != "second" {
		t.Errorf("List = %+v, %v; want first then second", got, err)
	}
}

func TestDeleteIsIdempotent(t *testing.T) {
	s, _ := fresh(t)
	s.Put(Session{Name: "app", Dir: "/a"})
	if err := s.Delete("app"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got, _ := s.Get("app"); got != nil {
		t.Error("still present after Delete")
	}
	if err := s.Delete("app"); err != nil {
		t.Errorf("Delete of an absent session: %v", err)
	}
}

func TestPutRejectsAnEmptyName(t *testing.T) {
	s, _ := fresh(t)
	if err := s.Put(Session{Dir: "/a"}); err == nil {
		t.Error("expected an error for an empty session name")
	}
}

// The master session and a human over SSH run cbx at the same time; a
// read-modify-write over a JSON file loses one of them, hence SQLite.
func TestConcurrentPutsDoNotLoseUpdates(t *testing.T) {
	s, _ := fresh(t)
	const n = 20
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if err := s.Put(Session{Name: string(rune('a'+i)) + "-sess", Dir: "/w"}); err != nil {
				t.Errorf("concurrent Put: %v", err)
			}
		})
	}
	wg.Wait()
	if got, _ := s.List(); len(got) != n {
		t.Errorf("List = %d sessions, want %d — writes were lost", len(got), n)
	}
}

// Every session recorded before headless sessions existed was a tmux session.
func TestExistingSessionsMigrateToInteractive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	if err := open(t, path).Put(Session{Name: "legacy", Dir: "/workspace/legacy"}); err != nil {
		t.Fatal(err)
	}
	got, _ := open(t, path).Get("legacy")
	if got == nil || got.Kind != Interactive {
		t.Fatalf("kind = %v, want %q", got, Interactive)
	}
}

// The path goes into a URI: a directory named "...90#01" once truncated the
// filename at the '#' and resolved two databases to one file.
func TestAPathWithURIMetacharactersOpensItsOwnDatabase(t *testing.T) {
	base := t.TempDir()
	for _, dir := range []string{"plain", "has#hash", "has?question", "has space"} {
		s := open(t, filepath.Join(base, dir, "s.db"))
		if err := s.Put(Session{Name: "only-here", Dir: dir}); err != nil {
			t.Fatal(err)
		}
		if all, err := s.List(); err != nil || len(all) != 1 {
			t.Errorf("%s: found %d sessions (%v), want 1 — the database is shared with another path", dir, len(all), err)
		}
	}
}
