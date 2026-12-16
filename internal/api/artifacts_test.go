package api

// The artifact register decides what a caller may fetch. A session directory holds a cloned repository,
// scratch files and whatever else, none of it a caller's business, so these are mostly about what stays
// unreachable.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vutran1710/claudebox/internal/store"
)

// produced sets up a session whose every turn writes files into its directory, as a real turn would.
func produced(t *testing.T, name string, files map[string]string) (*harness, store.Session) {
	t.Helper()
	var dir string
	echo := (&claudeCalls{}).echo("written")
	h := answering(t, func(ctx context.Context, bin string, args, env []string, line, stderr func([]byte)) ([]byte, error) {
		writeFiles(t, dir, files)
		return echo(ctx, bin, args, env, line, stderr)
	})
	sess := h.headlessSession(name, "uuid-"+name, 1)
	dir = sess.Dir
	return h, sess
}

func declare(paths ...string) map[string]any {
	return map[string]any{"prompt": "go", "respond_within": "30s", "artifacts": paths}
}

func TestArtifactRegister(t *testing.T) {
	h, sess := produced(t, "rep", map[string]string{"report.html": "<h1>Q3</h1>", "scratch.tmp": "b"})
	writeFiles(t, sess.Dir, map[string]string{".env": "API_KEY=hunter2", "src/private.go": "package secret", "notes.txt": "c"})
	cases := []exchange{
		// Rejected at request time, so a typo costs a round trip rather than a report.
		{"POST", "/sessions/rep/query", declare("../../../etc/passwd"), 400, ""},
		{"POST", "/sessions/rep/query", declare("/etc/passwd"), 400, ""},
		{"POST", "/sessions/rep/query", declare(""), 400, ""},
		{"POST", "/sessions/rep/query", declare("report.html", "appendix.html"), 200, ""},
		{"GET", "/sessions/rep/artifacts/report.html", nil, 200, "<h1>Q3</h1>"},
		{"GET", "/sessions/rep/artifacts/.env", nil, 404, "!hunter2"},
		{"GET", "/sessions/rep/artifacts/src/private.go", nil, 404, ""},
		{"GET", "/sessions/rep/artifacts/report.html.bak", nil, 404, ""},
		// Declared but never written is not an artifact.
		{"GET", "/sessions/rep/artifacts/appendix.html", nil, 404, ""},
		{"GET", "/sessions/never/artifacts", nil, 404, ""},
	}
	for _, e := range cases {
		h.expect(t, e)
	}
	if ct := h.do("GET", "/sessions/rep/artifacts/report.html", nil).Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
	list, _ := h.json(h.do("GET", "/sessions/rep/artifacts", nil))["artifacts"].([]any)
	if len(list) != 1 {
		t.Fatalf("listed %v, want only report.html", list)
	}
	// The digest lets a caller confirm that what it fetched is what was produced.
	if only := list[0].(map[string]any); only["path"] != "report.html" || only["sha256"] == nil || only["sha256"] == "" || only["job"] == nil || only["job"] == "" {
		t.Errorf("listed %v, want report.html with its digest and job", only)
	}
}

// A symlink planted after registration must not turn a registration into a way out.
func TestARegisteredPathIsStillCheckedOnFetch(t *testing.T) {
	h, sess := produced(t, "swap", map[string]string{"report.html": "real"})
	h.expect(t, exchange{"POST", "/sessions/swap/query", declare("report.html"), 200, ""})
	secret := filepath.Join(t.TempDir(), "secret.txt")
	writeFiles(t, "/", map[string]string{secret: "PRIVATE"})
	os.Remove(filepath.Join(sess.Dir, "report.html"))
	if err := os.Symlink(secret, filepath.Join(sess.Dir, "report.html")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	h.expect(t, exchange{"GET", "/sessions/swap/artifacts/report.html", nil, 0, "!PRIVATE"})
}

func TestArtifactsExpireWithTheirFiles(t *testing.T) {
	if DefaultArtifactTTL != 4*time.Hour {
		t.Errorf("DefaultArtifactTTL = %v, want 4h", DefaultArtifactTTL)
	}
	h, sess := produced(t, "ttl", map[string]string{"report.html": "confidential"})
	clock := time.Now()
	h.now = func() time.Time { return clock }
	h.Store.WithClock(func() time.Time { return clock })
	h.ArtifactTTL = time.Hour
	writeFiles(t, sess.Dir, map[string]string{"notes.md": "someone's work", "src/main.go": "package main"})
	h.expect(t, exchange{"POST", "/sessions/ttl/query", declare("report.html"), 200, ""})
	h.expect(t, exchange{"GET", "/sessions/ttl/artifacts/report.html", nil, 200, ""})

	clock = clock.Add(2 * time.Hour)
	h.expect(t, exchange{"GET", "/sessions/ttl/artifacts/report.html", nil, 404, ""})
	h.expect(t, exchange{"GET", "/sessions/ttl/artifacts", nil, 200, "!report.html"})
	h.sweepArtifacts()

	// Expiry means the file too, which holds customer data; what was never registered is not the janitor's.
	if _, err := os.Stat(filepath.Join(sess.Dir, "report.html")); !os.IsNotExist(err) {
		t.Error("an expired artifact is still on disk: the TTL only hid it")
	}
	for _, kept := range []string{"notes.md", "src/main.go"} {
		if _, err := os.Stat(filepath.Join(sess.Dir, kept)); err != nil {
			t.Errorf("the janitor deleted %s, which was never an artifact", kept)
		}
	}
}

func TestDeletingASessionClearsItsRegister(t *testing.T) {
	h, _ := produced(t, "gone", map[string]string{"report.html": "ok"})
	h.expect(t, exchange{"POST", "/sessions/gone/query", declare("report.html"), 200, ""})
	h.expect(t, exchange{"DELETE", "/sessions/gone", nil, 200, ""})
	// A name reused later must not inherit what the last session could hand back.
	if got, _ := h.Store.Artifacts("gone"); len(got) != 0 {
		t.Errorf("the register survived the session: %v", got)
	}
	h.sweepArtifacts()
}
