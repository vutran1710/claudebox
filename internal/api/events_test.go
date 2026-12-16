package api

// GET /jobs/{id}/events, read over a real listener: whether an event arrives
// while the turn is still running is the behaviour, and a recorder only shows
// the body once the handler has returned.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vutran1710/claudebox/internal/store"
)

func textLine(s string) string {
	return fmt.Sprintf(`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":%q}}}`, s)
}

const stepLine = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_path":"a.txt"}}]}}`

// narrating writes one line of text, waits for release, then calls a tool,
// writes more and answers.
func narrating(release <-chan struct{}) func(context.Context, string, []string, []string, func([]byte)) ([]byte, error) {
	return func(ctx context.Context, _ string, _ []string, _ []string, line func([]byte)) ([]byte, error) {
		line([]byte(textLine("Reading")))
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		line([]byte(stepLine))
		line([]byte(textLine("Done.")))
		return []byte(result("uuid-q", "Done.", 1)), nil
	}
}

// frames reads server-sent events until the stream closes, as "<id> <event>"
// or "end <status>", with each event's `at`. after, when set, runs once the
// first frame has arrived.
func frames(t *testing.T, resp *http.Response, after func()) ([]string, []int64) {
	t.Helper()
	var got []string
	var ats []int64
	var id, event string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "id: "):
			id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: ") && event == "end":
			got = append(got, "end "+strings.Trim(strings.TrimPrefix(line, `data: {"status":`), `"}`))
		case strings.HasPrefix(line, "data: "):
			got = append(got, id+" "+event)
			var stamped struct{ At int64 }
			json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &stamped)
			ats = append(ats, stamped.At)
		case line == "" && after != nil && len(got) == 1:
			after()
			after = nil
		}
	}
	return got, ats
}

func TestJobEventsStream(t *testing.T) {
	cases := []struct {
		name string
		// act finishes the job: "release" lets it answer, "cancel" deletes it.
		act string
		// during acts once the first event has been read rather than before connecting.
		during bool
		query  string
		lastID string
		job    string
		code   int
		want   []string
	}{
		{name: "a running job's events arrive as it produces them, then how it ended", act: "release", during: true, code: 200,
			want: []string{"1 text", "2 step", "3 text", "end done"}},
		{name: "Last-Event-ID replays only what came after it", act: "release", lastID: "2", code: 200,
			want: []string{"3 text", "end done"}},
		{name: "?after= replays only what came after it, for a client that cannot set the header", act: "release", query: "?after=2", code: 200,
			want: []string{"3 text", "end done"}},
		{name: "a finished job replays every event, then how it ended", act: "release", code: 200,
			want: []string{"1 text", "2 step", "3 text", "end done"}},
		{name: "respond_within closes a running job's stream with no end", query: "?respond_within=1s", code: 200,
			want: []string{"1 text"}},
		{name: "a cancelled job ends cancelled", act: "cancel", code: 200,
			want: []string{"1 text", "end cancelled"}},
		{name: "an unknown job is 404", job: "j_nope", code: 404},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			released := false
			t.Cleanup(func() {
				if !released {
					close(release)
				}
			})
			h := answering(t, narrating(release))
			h.headlessSession("q", "uuid-q", 1)
			srv := httptest.NewServer(h.Handler())
			t.Cleanup(srv.Close)
			id, _ := h.json(h.do("POST", "/sessions/q/query", map[string]any{"prompt": "hi", "respond_within": 0}))["job"].(string)
			act := func() {
				switch tc.act {
				case "release":
					close(release)
					released = true
					h.settled(id)
				case "cancel":
					h.do("DELETE", "/jobs/"+id, nil)
				}
			}
			h.eventCount(id, 1)
			if !tc.during {
				act()
			}
			job := id
			if tc.job != "" {
				job = tc.job
			}
			req, _ := http.NewRequest("GET", srv.URL+"/jobs/"+job+"/events"+tc.query, nil)
			req.Header.Set("Authorization", "Bearer "+testKey)
			if tc.lastID != "" {
				req.Header.Set("Last-Event-ID", tc.lastID)
			}
			client := &http.Client{Timeout: 10 * time.Second}

			resp, err := client.Do(req)

			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.code {
				t.Fatalf("code = %d, want %d", resp.StatusCode, tc.code)
			}
			if tc.code != 200 {
				return
			}
			var during func()
			if tc.during {
				during = act
			}
			got, ats := frames(t, resp, during)
			if strings.Join(got, ", ") != strings.Join(tc.want, ", ") {
				t.Errorf("frames %q, want %q", got, tc.want)
			}
			if tc.during && !slices.IsSorted(ats) || slices.Contains(ats, 0) {
				t.Errorf("event times %v are missing or go backwards", ats)
			}
		})
	}
}

// settled waits for a job to stop running.
func (h *harness) settled(id string) {
	h.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if job, _ := h.Store.JobByID(id); job != nil && job.Status != store.Running {
			return
		}
	}
	h.t.Fatalf("job %s never finished", id)
}

// eventCount waits for a job to have recorded n events.
func (h *harness) eventCount(id string, n int) {
	h.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if events, _ := h.Store.JobEvents(id, 0); len(events) >= n {
			return
		}
	}
	h.t.Fatalf("job %s never recorded %d events", id, n)
}
