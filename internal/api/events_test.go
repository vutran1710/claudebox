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
	"sync"
	"testing"
	"time"

	"github.com/vutran1710/claudebox/internal/store"
)

func textLine(s string) string {
	return fmt.Sprintf(`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":%q}}}`, s)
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
			ch := make(chan struct{})
			// Claude writes a line of text, waits for release, then calls a tool, writes more and answers.
			h := answering(t, func(ctx context.Context, _ string, _ []string, _ []string, line, _ func([]byte)) ([]byte, error) {
				line([]byte(textLine("Reading")))
				select {
				case <-ch:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				line([]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_path":"a.txt"}}]}}`))
				line([]byte(textLine("Done.")))
				return []byte(result("uuid-q", "Done.", 1)), nil
			})
			release := sync.OnceFunc(func() { close(ch) })
			t.Cleanup(release)
			h.headlessSession("q", "uuid-q", 1)
			srv := httptest.NewServer(h.Handler())
			t.Cleanup(srv.Close)
			id := h.start(t)
			act := func() {
				switch tc.act {
				case "release":
					release()
					waitFor(t, 5*time.Second, func() bool { job, _ := h.Store.JobByID(id); return job != nil && job.Status != store.Running })
				case "cancel":
					h.do("DELETE", "/jobs/"+id, nil)
				}
			}
			waitFor(t, 5*time.Second, func() bool { events, _ := h.Store.JobEvents(id, 0); return len(events) > 0 })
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
			// Each frame as "<id> <event>" or "end <status>", with each event's `at`.
			var got []string
			var ats []int64
			var frame, event string
			for scanner := bufio.NewScanner(resp.Body); scanner.Scan(); {
				switch line := scanner.Text(); {
				case strings.HasPrefix(line, "id: "):
					frame = strings.TrimPrefix(line, "id: ")
				case strings.HasPrefix(line, "event: "):
					event = strings.TrimPrefix(line, "event: ")
				case strings.HasPrefix(line, "data: ") && event == "end":
					got = append(got, "end "+strings.Trim(strings.TrimPrefix(line, `data: {"status":`), `"}`))
				case strings.HasPrefix(line, "data: "):
					got = append(got, frame+" "+event)
					var stamped struct{ At int64 }
					json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &stamped)
					ats = append(ats, stamped.At)
				case line == "" && tc.during && len(got) == 1:
					act()
				}
			}
			if strings.Join(got, ", ") != strings.Join(tc.want, ", ") {
				t.Errorf("frames %q, want %q", got, tc.want)
			}
			if tc.during && !slices.IsSorted(ats) || slices.Contains(ats, 0) {
				t.Errorf("event times %v are missing or go backwards", ats)
			}
		})
	}
}
