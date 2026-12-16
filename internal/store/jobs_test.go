package store

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Jobs are rows rather than a map in the server so that expiry survives the
// process that scheduled it. These drive a real SQLite file with an injected
// clock, so nothing here sleeps.

func running(id, session string, expires time.Duration) Job {
	return Job{ID: id, SessionName: session, Status: Running, Prompt: "hello", ExpiresAt: now.Add(expires)}
}

func TestJobRoundTrips(t *testing.T) {
	s, _ := fresh(t)
	if err := s.CreateJob(running("j1", "alpha", time.Hour)); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	got, err := s.JobByID("j1")
	if err != nil || got == nil || got.SessionName != "alpha" || got.Status != Running || got.Prompt != "hello" {
		t.Errorf("JobByID = %+v, %v; round trip lost fields", got, err)
	}
}

// Two --resume processes on one session would interleave turns.
func TestOnlyOneRunningJobPerSession(t *testing.T) {
	for _, tc := range []struct {
		name, then, session string
		want                error
	}{
		{"same session is busy", "", "alpha", ErrSessionBusy},
		{"a different session is not blocked", "", "beta", nil},
		{"a finished job frees the session", "finish", "alpha", nil},
		{"boot recovery unwedges the session", "recover", "alpha", nil},
	} {
		s, _ := fresh(t)
		if err := s.CreateJob(running("j1", "alpha", time.Hour)); err != nil {
			t.Fatalf("first job: %v", err)
		}
		var err error
		switch tc.then {
		case "finish":
			err = s.FinishJob("j1", Done, "the answer", "")
		case "recover":
			_, err = s.RecoverRunningJobs()
		}
		if err != nil {
			t.Fatalf("%s: %s: %v", tc.name, tc.then, err)
		}
		if err := s.CreateJob(running("j2", tc.session, time.Hour)); err != tc.want {
			t.Errorf("%s: second job on %s: got %v, want %v", tc.name, tc.session, err, tc.want)
		}
	}
}

// A running job keeps its row past expiry, or it is pulled out from under the
// client waiting on it; a finished one reads as gone even before the
// ten-minute janitor sweeps it.
func TestExpiry(t *testing.T) {
	for _, tc := range []struct {
		name             string
		finished, sweep  bool
		wantStillPresent bool
	}{
		{"sweep spares a running job past its expiry", false, true, true},
		{"an expired job reads as gone before the sweep reaches it", true, false, false},
	} {
		s, clock := fresh(t)
		s.CreateJob(running("j1", "alpha", time.Minute))
		if tc.finished {
			s.FinishJob("j1", Done, "answer", "")
		}
		*clock = now.Add(time.Hour)
		if tc.sweep {
			if _, err := s.Sweep(); err != nil {
				t.Fatalf("%s: Sweep: %v", tc.name, err)
			}
		}
		if got, _ := s.JobByID("j1"); (got != nil) != tc.wantStillPresent {
			t.Errorf("%s: JobByID = %+v, want present %v", tc.name, got, tc.wantStillPresent)
		}
	}
}

func TestSweepDeletesExpiredFinishedJobs(t *testing.T) {
	s, clock := fresh(t)
	s.CreateJob(running("j1", "alpha", time.Hour))
	s.FinishJob("j1", Done, "answer", "")
	s.CreateJob(running("j2", "beta", 3*time.Hour))
	for _, id := range []string{"j1", "j2"} {
		s.AddJobEvent(JobEvent{JobID: id, Seq: 1, Kind: "text", Data: `{"delta":"hi"}`})
	}
	*clock = now.Add(2 * time.Hour)
	if n, err := s.Sweep(); err != nil || n != 1 {
		t.Errorf("Sweep = %d, %v; want 1 job swept", n, err)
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
}

func TestJobEventsReadAfterASeq(t *testing.T) {
	s, _ := fresh(t)
	for seq := 1; seq <= 3; seq++ {
		s.AddJobEvent(JobEvent{JobID: "j1", Seq: seq, Kind: "text", Data: fmt.Sprintf(`{"delta":"%d"}`, seq), At: now.Add(time.Duration(seq) * time.Second)})
	}
	s.AddJobEvent(JobEvent{JobID: "j2", Seq: 4, Kind: "text", Data: `{"delta":"other"}`})
	for after, want := range map[int]string{0: "1 2 3", 2: "3", 3: ""} {
		events, err := s.JobEvents("j1", after)
		var seqs []string
		for _, e := range events {
			seqs = append(seqs, fmt.Sprint(e.Seq))
			if at := now.Add(time.Duration(e.Seq) * time.Second); !e.At.Equal(at) {
				t.Errorf("event %d at %v, want %v", e.Seq, e.At, at)
			}
		}
		if err != nil || strings.Join(seqs, " ") != want {
			t.Errorf("JobEvents(after %d) = %q, %v; want %q", after, seqs, err, want)
		}
	}
}

// Without recovery a client would poll a ghost for ever.
func TestBootRecoveryMarksRunningJobsInterrupted(t *testing.T) {
	s, _ := fresh(t)
	s.CreateJob(running("j1", "alpha", time.Hour))
	if n, err := s.RecoverRunningJobs(); err != nil || n != 1 {
		t.Errorf("RecoverRunningJobs = %d, %v; want 1", n, err)
	}
	if got, _ := s.JobByID("j1"); got == nil || got.Status != Interrupted {
		t.Fatalf("status = %v, want %q", got, Interrupted)
	}
}

func TestRunningJobFindsTheQueryInFlight(t *testing.T) {
	s, _ := fresh(t)
	s.CreateJob(running("j1", "alpha", time.Hour))
	if got, err := s.RunningJob("alpha"); err != nil || got == nil || got.ID != "j1" {
		t.Fatalf("RunningJob = %v, %v; want j1", got, err)
	}
	if other, _ := s.RunningJob("beta"); other != nil {
		t.Error("found a running job for a session that has none")
	}
}

func TestDeleteJobIsIdempotent(t *testing.T) {
	s, _ := fresh(t)
	if err := s.DeleteJob("never-existed"); err != nil {
		t.Errorf("deleting an absent job: %v", err)
	}
}
