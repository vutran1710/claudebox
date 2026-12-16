package store

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Jobs are rows rather than a map in the server so that expiry survives the
// process that scheduled it. These drive a real SQLite file with an injected
// clock, so nothing here sleeps.

func jobStore(t *testing.T, now func() time.Time) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s.WithClock(now)
}

func at(ts string) time.Time {
	v, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		panic(err)
	}
	return v
}

func running(id, session string, expires time.Time) Job {
	return Job{ID: id, SessionName: session, Status: Running, Prompt: "hello", ExpiresAt: expires}
}

// Each row gets a store whose clock reads *clock, which starts at now; a row
// moves time on by assigning to *clock.
func TestJobs(t *testing.T) {
	cases := []struct {
		name  string
		check func(t *testing.T, s *Store, now time.Time, clock *time.Time)
	}{
		{"job round trips", func(t *testing.T, s *Store, now time.Time, _ *time.Time) {
			want := running("j1", "alpha", now.Add(time.Hour))
			if err := s.CreateJob(want); err != nil {
				t.Fatalf("CreateJob: %v", err)
			}
			got, err := s.JobByID("j1")
			if err != nil || got == nil {
				t.Fatalf("JobByID: %v %v", got, err)
			}
			if got.SessionName != "alpha" || got.Status != Running || got.Prompt != "hello" {
				t.Errorf("round trip lost fields: %+v", got)
			}
		}},
		{"only one running job per session", func(t *testing.T, s *Store, now time.Time, _ *time.Time) {
			if err := s.CreateJob(running("j1", "alpha", now.Add(time.Hour))); err != nil {
				t.Fatalf("first job: %v", err)
			}
			err := s.CreateJob(running("j2", "alpha", now.Add(time.Hour)))
			if err != ErrSessionBusy {
				t.Fatalf("second concurrent job on one session: got %v, want ErrSessionBusy — two --resume processes would interleave turns", err)
			}
		}},
		{"a finished job frees the session", func(t *testing.T, s *Store, now time.Time, _ *time.Time) {
			s.CreateJob(running("j1", "alpha", now.Add(time.Hour)))
			if err := s.FinishJob("j1", Done, "the answer", ""); err != nil {
				t.Fatalf("FinishJob: %v", err)
			}
			if err := s.CreateJob(running("j2", "alpha", now.Add(time.Hour))); err != nil {
				t.Errorf("session still locked after its job finished: %v", err)
			}
		}},
		{"a different session is not blocked", func(t *testing.T, s *Store, now time.Time, _ *time.Time) {
			s.CreateJob(running("j1", "alpha", now.Add(time.Hour)))
			if err := s.CreateJob(running("j2", "beta", now.Add(time.Hour))); err != nil {
				t.Errorf("a second session was blocked by the first: %v", err)
			}
		}},
		{"sweep deletes expired finished jobs", func(t *testing.T, s *Store, now time.Time, clock *time.Time) {
			s.CreateJob(running("j1", "alpha", now.Add(time.Hour)))
			s.FinishJob("j1", Done, "answer", "")
			s.CreateJob(running("j2", "beta", now.Add(3*time.Hour)))
			for _, id := range []string{"j1", "j2"} {
				s.AddJobEvent(JobEvent{JobID: id, Seq: 1, Kind: "text", Data: `{"delta":"hi"}`})
			}

			*clock = now.Add(2 * time.Hour)
			n, err := s.Sweep()
			if err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			if n != 1 {
				t.Errorf("swept %d jobs, want 1", n)
			}
			if got, _ := s.JobByID("j1"); got != nil {
				t.Error("an expired job survived the sweep")
			}
			if swept, _ := s.JobEvents("j1", 0); len(swept) != 0 {
				t.Errorf("the swept job's events survived: %v", swept)
			}
			if kept, _ := s.JobEvents("j2", 0); len(kept) != 1 {
				t.Errorf("a kept job lost its events: %v", kept)
			}
		}},
		{"job events read after a seq", func(t *testing.T, s *Store, now time.Time, _ *time.Time) {
			for seq := 1; seq <= 3; seq++ {
				s.AddJobEvent(JobEvent{JobID: "j1", Seq: seq, Kind: "text", Data: fmt.Sprintf(`{"delta":"%d"}`, seq), At: now.Add(time.Duration(seq) * time.Second)})
			}
			s.AddJobEvent(JobEvent{JobID: "j2", Seq: 4, Kind: "text", Data: `{"delta":"other"}`})

			cases := []struct {
				after int
				seqs  string
			}{
				{0, "1 2 3"},
				{2, "3"},
				{3, ""},
			}
			for _, tc := range cases {
				events, err := s.JobEvents("j1", tc.after)
				if err != nil {
					t.Fatalf("JobEvents: %v", err)
				}
				var seqs []string
				for _, e := range events {
					seqs = append(seqs, fmt.Sprint(e.Seq))
					if want := now.Add(time.Duration(e.Seq) * time.Second); !e.At.Equal(want) {
						t.Errorf("event %d at %v, want %v", e.Seq, e.At, want)
					}
				}
				if strings.Join(seqs, " ") != tc.seqs {
					t.Errorf("after %d: seqs %q, want %q", tc.after, seqs, tc.seqs)
				}
			}
		}},
		{"sweep spares a running job past its expiry", func(t *testing.T, s *Store, now time.Time, clock *time.Time) {
			s.CreateJob(running("j1", "alpha", now.Add(time.Minute)))

			*clock = now.Add(time.Hour)
			if _, err := s.Sweep(); err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			// A query still going must keep its row, or it is pulled out from under
			// the client waiting on it.
			if got, _ := s.JobByID("j1"); got == nil {
				t.Fatal("a still-running job was swept — its client is waiting on that row")
			}
		}},
		{"an expired job reads as gone before the sweep reaches it", func(t *testing.T, s *Store, now time.Time, clock *time.Time) {
			s.CreateJob(running("j1", "alpha", now.Add(time.Minute)))
			s.FinishJob("j1", Done, "answer", "")

			*clock = now.Add(time.Hour)
			// The janitor runs every ten minutes; the interval must not show through
			// to a caller as an answer that is alive again.
			if got, _ := s.JobByID("j1"); got != nil {
				t.Error("an expired job was readable because the sweep had not run yet")
			}
		}},
		{"boot recovery marks running jobs interrupted", func(t *testing.T, s *Store, now time.Time, _ *time.Time) {
			s.CreateJob(running("j1", "alpha", now.Add(time.Hour)))
			n, err := s.RecoverRunningJobs()
			if err != nil {
				t.Fatalf("RecoverRunningJobs: %v", err)
			}
			if n != 1 {
				t.Errorf("recovered %d, want 1", n)
			}
			got, _ := s.JobByID("j1")
			if got == nil || got.Status != Interrupted {
				t.Fatalf("status = %v, want %q — a client would otherwise poll a ghost for ever", got, Interrupted)
			}
		}},
		{"boot recovery unwedges the session", func(t *testing.T, s *Store, now time.Time, _ *time.Time) {
			s.CreateJob(running("j1", "alpha", now.Add(time.Hour)))
			s.RecoverRunningJobs()
			// The unique index is cleared by the same statement, so a session is not
			// left permanently busy by a job that died with the last process.
			if err := s.CreateJob(running("j2", "alpha", now.Add(time.Hour))); err != nil {
				t.Errorf("session still wedged after recovery: %v", err)
			}
		}},
		{"running job finds the query in flight", func(t *testing.T, s *Store, now time.Time, _ *time.Time) {
			s.CreateJob(running("j1", "alpha", now.Add(time.Hour)))
			got, err := s.RunningJob("alpha")
			if err != nil || got == nil || got.ID != "j1" {
				t.Fatalf("RunningJob = %v, %v; want j1", got, err)
			}
			if other, _ := s.RunningJob("beta"); other != nil {
				t.Error("found a running job for a session that has none")
			}
		}},
		{"delete job is idempotent", func(t *testing.T, s *Store, _ time.Time, _ *time.Time) {
			if err := s.DeleteJob("never-existed"); err != nil {
				t.Errorf("deleting an absent job: %v", err)
			}
		}},
		{"headless session fields round trip", func(t *testing.T, s *Store, _ time.Time, _ *time.Time) {
			want := Session{
				Name: "api-work", Dir: "/workspace/api-work", Kind: Headless,
				ClaudeSessionID: "11111111-1111-1111-1111-111111111111",
				SystemPrompt:    "be terse", PermissionMode: "bypassPermissions", Turns: 3,
			}
			if err := s.Put(want); err != nil {
				t.Fatal(err)
			}
			got, _ := s.Get("api-work")
			if got == nil {
				t.Fatal("session vanished")
			}
			if got.Kind != Headless || got.ClaudeSessionID != want.ClaudeSessionID ||
				got.SystemPrompt != want.SystemPrompt || got.PermissionMode != want.PermissionMode || got.Turns != 3 {
				t.Errorf("round trip lost fields: %+v", got)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := at("2026-01-01T12:00:00Z")
			clock := now
			s := jobStore(t, func() time.Time { return clock })
			tc.check(t, s, now, &clock)
		})
	}
}

// Each row opens the database file at its own path, outside the open and
// jobStore helpers, because the path itself is what it exercises.
func TestDatabasePath(t *testing.T) {
	base := t.TempDir()
	inDir := func(name string) func(t *testing.T) string {
		return func(t *testing.T) string {
			dir := filepath.Join(base, name)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(dir, "s.db")
		}
	}
	// The database path goes into a URI, so characters with meaning there must
	// survive it. A directory named "...90#01" silently truncated the filename at
	// the '#' and resolved two databases to one file.
	opensItsOwnDatabase := func(t *testing.T, path string) {
		s, err := Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer s.Close()
		if err := s.Put(Session{Name: "only-here", Dir: filepath.Dir(path)}); err != nil {
			t.Fatal(err)
		}
		all, err := s.List()
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 1 {
			t.Fatalf("found %d sessions, want 1 — this database is shared with another path", len(all))
		}
	}
	cases := []struct {
		name  string
		path  func(t *testing.T) string
		check func(t *testing.T, path string)
	}{
		{"existing sessions migrate to interactive", func(t *testing.T) string { return filepath.Join(t.TempDir(), "old.db") }, func(t *testing.T, path string) {
			// A database written before the API existed: Put goes through the same
			// migration, so the assertion is that the default is the right one.
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Put(Session{Name: "legacy", Dir: "/workspace/legacy"}); err != nil {
				t.Fatal(err)
			}
			s.Close()

			reopened, err := Open(path)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			defer reopened.Close()
			got, _ := reopened.Get("legacy")
			if got == nil || got.Kind != Interactive {
				t.Fatalf("kind = %v, want %q — every session recorded before this feature was a tmux session", got, Interactive)
			}
		}},
		{"plain", inDir("plain"), opensItsOwnDatabase},
		{"has#hash", inDir("has#hash"), opensItsOwnDatabase},
		{"has?question", inDir("has?question"), opensItsOwnDatabase},
		{"has space", inDir("has space"), opensItsOwnDatabase},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, tc.path(t))
		})
	}
}
