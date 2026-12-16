package api

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Detaching is the one part of this that cannot be asserted from a value: the
// behaviours that matter are what survives a parent exiting and what a kernel
// does with a lock when a process dies. These drive real processes.

func TestLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serve.lock")
	if _, running := RunningPID(path); running {
		t.Error("reported a running server with no lock file at all")
	}
	lock, err := AcquireLock(path)
	if err != nil {
		t.Fatalf("AcquireLock: %v", err)
	}
	if pid, running := RunningPID(path); !running || pid != os.Getpid() {
		t.Errorf("RunningPID = %d, %v while this process holds the lock", pid, running)
	}
	if _, err := AcquireLock(path); err != ErrAlreadyRunning {
		t.Errorf("second AcquireLock = %v, want ErrAlreadyRunning", err)
	}
	lock.Release()
	if _, running := RunningPID(path); running {
		t.Error("reported a running server from a released lock file")
	}
	again, err := AcquireLock(path)
	if err != nil {
		t.Fatalf("lock not released: %v", err)
	}
	again.Release()
}

// The helper is this test binary. Generating a separate one does not work:
// a file outside the module cannot import an internal/ package, and the tests
// that matter most here were silently skipping because of it.
//
// TestMain re-enters as a lock holder when CBX_TEST_HOLD_LOCK names a path.

func TestMain(m *testing.M) {
	if path := os.Getenv("CBX_TEST_HOLD_LOCK"); path != "" {
		lock, err := AcquireLock(path)
		if err != nil {
			os.Stderr.WriteString("lock: " + err.Error() + "\n")
			os.Exit(1)
		}
		defer lock.Release()
		os.Stdout.WriteString("held\n")
		time.Sleep(10 * time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// detachedHolder starts a detached process holding the lock at path, through
// the real Detach code path, and returns its pid.
func detachedHolder(t *testing.T, path, logPath string) int {
	t.Helper()
	t.Setenv("CBX_TEST_HOLD_LOCK", path)
	pid, err := Detach(nil, logPath)
	if err != nil {
		t.Fatalf("Detach: %v", err)
	}
	t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL) })
	waitFor(t, 10*time.Second, func() bool { _, running := RunningPID(path); return running })
	if _, running := RunningPID(path); !running {
		raw, _ := os.ReadFile(logPath)
		t.Fatalf("the detached process never took the lock; log: %s", raw)
	}
	return pid
}

// SIGKILL leaves nothing but the kernel to drop the lock. This is why it is a lock file and not a PID
// file: a PID outlives its process and gets recycled, and a stop signal aimed at it hits whoever has it.
func TestTheLockIsReleasedWhenTheProcessDies(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "serve.lock")
	pid := detachedHolder(t, path, filepath.Join(dir, "serve.log"))
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { _, running := RunningPID(path); return !running })
	if _, running := RunningPID(path); running {
		t.Fatal("the lock survived SIGKILL")
	}
}

func TestADetachedServerLeavesItsParentAndStops(t *testing.T) {
	dir := t.TempDir()
	path, logPath := filepath.Join(dir, "serve.lock"), filepath.Join(dir, "serve.log")
	pid := detachedHolder(t, path, logPath)

	// Borrowing the caller's stdio was the previous attempt's bug, and a terminal held open keeps ssh open.
	waitFor(t, 10*time.Second, func() bool { raw, _ := os.ReadFile(logPath); return strings.Contains(string(raw), "held") })
	if raw, _ := os.ReadFile(logPath); !strings.Contains(string(raw), "held") {
		t.Errorf("the detached process's output did not reach the log: %q", raw)
	}
	// Setsid: it must survive this process and its terminal, so it is not our child.
	var status syscall.WaitStatus
	if got, err := syscall.Wait4(pid, &status, syscall.WNOHANG, nil); err == nil && got == pid {
		t.Error("the detached process is still a child of this one")
	}
	if err := StopDetached(path, 10*time.Second); err != nil {
		t.Fatalf("StopDetached: %v", err)
	}
	if _, running := RunningPID(path); running {
		t.Error("the server is still running after --stop")
	}
	// Already stopped is the outcome the caller asked for.
	if err := StopDetached(filepath.Join(dir, "absent.lock"), time.Second); err != nil {
		t.Errorf("StopDetached on nothing: %v", err)
	}
}

func waitFor(t *testing.T, limit time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}
