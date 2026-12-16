package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Argv is a value, so what gets run is asserted without Claude installed. The
// payloads below are real output captured from Claude Code 2.1.236 — a
// simplified fixture would pass while being wrong about the shape.

func argsOf(t *testing.T, r Request) string {
	t.Helper()
	return strings.Join(Args(r), " ")
}

func TestArgs(t *testing.T) {
	cases := []struct {
		name  string
		reqs  []Request
		check func(t *testing.T, r Request, got string)
	}{
		{"first query creates the conversation", []Request{{SessionID: "abc", Prompt: "hi", Fresh: true}}, func(t *testing.T, _ Request, got string) {
			if !strings.Contains(got, "--session-id abc") {
				t.Errorf("args %q do not create the conversation", got)
			}
			if strings.Contains(got, "--resume") {
				t.Error("resumed a conversation that does not exist yet")
			}
		}},
		{"later queries resume it", []Request{{SessionID: "abc", Prompt: "hi"}}, func(t *testing.T, _ Request, got string) {
			if !strings.Contains(got, "--resume abc") {
				t.Errorf("args %q do not resume", got)
			}
			if strings.Contains(got, "--session-id") {
				t.Error("tried to create a conversation that already exists")
			}
		}},
		{"output is always streamed json", []Request{
			{SessionID: "abc", Prompt: "hi", Fresh: true},
			{SessionID: "abc", Prompt: "hi", Fresh: false},
		}, func(t *testing.T, r Request, got string) {
			if !strings.Contains(got, "--output-format stream-json --verbose --include-partial-messages") {
				t.Errorf("fresh=%v: args %q do not stream json with partial messages", r.Fresh, got)
			}
			if !strings.Contains(got, "-p ") {
				t.Errorf("fresh=%v: args %q are not print mode", r.Fresh, got)
			}
		}},
		{"system prompt is appended not replaced", []Request{{SessionID: "a", Prompt: "hi", SystemPrompt: "be terse"}}, func(t *testing.T, _ Request, got string) {
			if !strings.Contains(got, "--append-system-prompt be terse") {
				t.Errorf("args %q do not append the system prompt", got)
			}
			// --system-prompt would discard the box's own CLAUDE.md.
			if strings.Contains(got, " --system-prompt ") {
				t.Error("replaced the system prompt instead of appending to it")
			}
		}},
		{"system prompt is omitted when empty", []Request{{SessionID: "a", Prompt: "hi"}}, func(t *testing.T, _ Request, got string) {
			if strings.Contains(got, "append-system-prompt") {
				t.Errorf("args %q pass an empty system prompt", got)
			}
		}},
		{"permission mode is passed through", []Request{
			{SessionID: "a", Prompt: "hi", PermissionMode: AcceptEdits},
			{SessionID: "a", Prompt: "hi", PermissionMode: Manual},
			{SessionID: "a", Prompt: "hi", PermissionMode: ""},
		}, func(t *testing.T, r Request, got string) {
			want := map[string]string{
				AcceptEdits: "--permission-mode acceptEdits",
				Manual:      "--permission-mode manual",
				"":          "--permission-mode " + DefaultPermissionMode,
			}[r.PermissionMode]
			if !strings.Contains(got, want) {
				t.Errorf("mode %q: args %q missing %q", r.PermissionMode, got, want)
			}
		}},
		{"prompt goes after a separator", []Request{{SessionID: "a", Prompt: "--not-a-flag"}}, func(t *testing.T, r Request, _ string) {
			args := Args(r)
			if args[len(args)-1] != "--not-a-flag" || args[len(args)-2] != "--" {
				t.Errorf("args %v do not end with `-- <prompt>` — a dash-leading prompt would be read as a flag", args)
			}
		}},
		{"model and effort are passed through", []Request{{SessionID: "a", Prompt: "hi", Model: "opus", Effort: XHigh}}, func(t *testing.T, _ Request, got string) {
			for _, want := range []string{"--model opus", "--effort xhigh"} {
				if !strings.Contains(got, want) {
					t.Errorf("args %q missing %q", got, want)
				}
			}
		}},
		{"model and effort are omitted when empty", []Request{{SessionID: "a", Prompt: "hi"}}, func(t *testing.T, _ Request, got string) {
			for _, unwanted := range []string{"--model", "--effort"} {
				if strings.Contains(got, unwanted) {
					t.Errorf("args %q pass an empty %s", got, unwanted)
				}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, r := range tc.reqs {
				tc.check(t, r, argsOf(t, r))
			}
		})
	}
}

func TestValidation(t *testing.T) {
	cases := []struct {
		name  string
		valid func(string) bool
		ok    []string
		bad   []string
		why   string
	}{
		{"valid permission mode", ValidPermissionMode,
			[]string{"", AcceptEdits, Auto, BypassPermissions, Manual},
			[]string{"yolo", "bypass", "BypassPermissions"}, ""},
		{"valid effort", ValidEffort,
			[]string{"", Low, Medium, High, XHigh, Max},
			[]string{"extreme", "XHIGH", "1", "high "}, ""},
		{"valid model accepts aliases names and variants", ValidModel,
			[]string{"", "opus", "sonnet", "claude-fable-5", "opus[1m]", "sonnet[1m]"}, nil, ""},
		// --model takes its value before the "--" that ends option parsing, so a name
		// beginning with a dash would be read as another flag. The third time this
		// distinction has bitten in this project.
		{"valid model rejects what claude would read as a flag", ValidModel, nil, []string{
			"--dangerously-skip-permissions",
			"-p",
			"opus --effort max",
			"opus;rm -rf /",
			"opus\nsonnet",
		}, " — it would reach claude as an argument"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, ok := range tc.ok {
				if !tc.valid(ok) {
					t.Errorf("%q rejected", ok)
				}
			}
			for _, bad := range tc.bad {
				if tc.valid(bad) {
					t.Errorf("%q accepted%s", bad, tc.why)
				}
			}
		})
	}
}

// Captured from Claude Code 2.1.236.
const realResult = `{"is_error":false,"duration_api_ms":0,"num_turns":1,"session_id":"11111111-1111-1111-1111-111111111111","usage":{"output_tokens":3},"subtype":"success","result":"BANANA","type":"result","duration_ms":2100}`

func TestParse(t *testing.T) {
	cases := []struct {
		name    string
		out     []byte
		wantErr bool
		check   func(t *testing.T, r *Result)
	}{
		{"result parses answer and session id", []byte(realResult), false, func(t *testing.T, r *Result) {
			if r.Answer != "BANANA" {
				t.Errorf("Answer = %q", r.Answer)
			}
			if r.SessionID != "11111111-1111-1111-1111-111111111111" {
				t.Errorf("SessionID = %q", r.SessionID)
			}
			if r.Turns != 1 || r.DurationMS != 2100 || r.IsError {
				t.Errorf("unexpected: %+v", r)
			}
		}},
		{"parse skips noise before the object", []byte("some warning on stderr\n" + realResult), false, func(t *testing.T, r *Result) {
			if r.Answer != "BANANA" {
				t.Errorf("Answer = %q", r.Answer)
			}
		}},
		// Claude announces the model it resolved before answering, so print mode can emit two
		// top-level objects. Decoding the whole buffer fails on the second; the result is the last.
		{"parse takes the result after a model announcement", []byte(`{"model":"claude-sonnet-5-5","query_source":"sdk"}` + "\n" + realResult), false, func(t *testing.T, r *Result) {
			if r.Answer != "BANANA" {
				t.Errorf("Answer = %q", r.Answer)
			}
		}},
		{"parse takes the result at the end of a stream", captured(t), false, func(t *testing.T, r *Result) {
			if r.Answer != "The content of a.txt is just one line: `hello`." || r.SessionID != "3404cd0c-f9de-41cc-80d7-9d9164a5582c" || r.Turns != 2 || r.IsError {
				t.Errorf("unexpected: %+v", r)
			}
		}},
		// A locally-handled command spends no tokens and returns an empty result while
		// reporting success. Parsing must surface that faithfully rather than treating
		// it as a failure — deciding what it means is the spec's job, not the parser's.
		{"a locally handled command parses as success", []byte(`{"is_error":false,"num_turns":0,"duration_api_ms":0,"session_id":"918dc472-621c-464f-8d7f-2ceec3b10615","subtype":"success","result":"","type":"result","duration_ms":21}`), false, func(t *testing.T, r *Result) {
			if r.IsError || r.Turns != 0 || r.Answer != "" {
				t.Errorf("unexpected: %+v", r)
			}
			if r.SessionID != "918dc472-621c-464f-8d7f-2ceec3b10615" {
				t.Errorf("SessionID = %q — the fork must be visible to the caller", r.SessionID)
			}
		}},
		{"garbage is an error not an empty answer", []byte("total nonsense"), true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Parse(tc.out)
			if tc.wantErr {
				if err == nil {
					t.Error("unparseable output became a successful empty answer")
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			tc.check(t, r)
		})
	}
}

// captured is a stream-json turn from Claude Code 2.1.332 that writes, reads a
// file and answers; trimmed of the init line's inventory and of partial tool
// input that named the machine's paths.
func captured(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/stream.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// capturedLine is the first captured line that matches.
func capturedLine(t *testing.T, match func(streamLine) bool) []byte {
	t.Helper()
	for _, line := range bytes.Split(captured(t), []byte("\n")) {
		var l streamLine
		if json.Unmarshal(line, &l) == nil && match(l) {
			return line
		}
	}
	t.Fatal("no captured line matches")
	return nil
}

func deltaOf(kind string) func(streamLine) bool {
	return func(l streamLine) bool { return l.Event != nil && l.Event.Delta != nil && l.Event.Delta.Type == kind }
}

func TestStreamLinesBecomeEvents(t *testing.T) {
	cases := []struct {
		name  string
		line  func(t *testing.T) []byte
		wants []string
	}{
		{"a text delta is text", func(t *testing.T) []byte { return capturedLine(t, deltaOf("text_delta")) }, []string{`text {"delta":"Reading"}`}},
		{"a tool call is a step with its whole input", func(t *testing.T) []byte {
			return capturedLine(t, func(l streamLine) bool {
				return l.Type == "assistant" && l.Message != nil && l.Message.Content[0].Type == "tool_use"
			})
		}, []string{`step {"input":{"file_path":"/tmp/probe/a.txt"},"tool":"Read"}`}},
		{"thinking is not an event", func(t *testing.T) []byte { return capturedLine(t, deltaOf("thinking_delta")) }, nil},
		{"partial tool input is not an event", func(t *testing.T) []byte { return capturedLine(t, deltaOf("input_json_delta")) }, nil},
		{"the init line is not an event", func(t *testing.T) []byte {
			return capturedLine(t, func(l streamLine) bool { return l.Type == "system" })
		}, nil},
		{"a rate limit notice is not an event", func(t *testing.T) []byte {
			return capturedLine(t, func(l streamLine) bool { return l.Type == "rate_limit_event" })
		}, nil},
		{"the result is not an event", func(t *testing.T) []byte {
			return capturedLine(t, func(l streamLine) bool { return l.Type == "result" })
		}, nil},
		{"a line that is not JSON is not an event", func(*testing.T) []byte { return []byte("Warning: something on stderr") }, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, e := range Events(tc.line(t)) {
				got = append(got, e.Kind+" "+string(e.Data))
			}
			if strings.Join(got, "|") != strings.Join(tc.wants, "|") {
				t.Errorf("events %q, want %q", got, tc.wants)
			}
		})
	}
}

// querySetup arranges one Query: the context and request to run it with, the
// client with its fake runner, and the assertions on what it returned.
type querySetup func(t *testing.T) (context.Context, *Client, Request, func(t *testing.T, r *Result, err error))

func TestQuery(t *testing.T) {
	fallsBack := func(fresh bool, refused, first, retry string) querySetup {
		return func(t *testing.T) (context.Context, *Client, Request, func(*testing.T, *Result, error)) {
			var seen []string
			c := New().WithRunner(func(_ context.Context, _ string, args []string, _ []string, _ func([]byte)) ([]byte, error) {
				seen = append(seen, strings.Join(args, " "))
				if len(seen) == 1 {
					return []byte(refused), errors.New("exit status 1")
				}
				return []byte(realResult), nil
			})
			return context.Background(), c, Request{SessionID: "abc", Prompt: "hi", Fresh: fresh}, func(t *testing.T, r *Result, err error) {
				if err != nil {
					t.Fatalf("Query: %v", err)
				}
				if r.Answer != "BANANA" || len(seen) != 2 || !strings.Contains(seen[0], first) || !strings.Contains(seen[1], retry) {
					t.Errorf("answer %q after %q", r.Answer, seen)
				}
			}
		}
	}
	cases := []struct {
		name  string
		setup querySetup
	}{
		{"query hands each event to the caller in order", func(t *testing.T) (context.Context, *Client, Request, func(*testing.T, *Result, error)) {
			text := capturedLine(t, deltaOf("text_delta"))
			step := capturedLine(t, func(l streamLine) bool { return l.Type == "assistant" && l.Message.Content[0].Type == "tool_use" })
			c := New().WithRunner(func(_ context.Context, _ string, _ []string, _ []string, line func([]byte)) ([]byte, error) {
				for _, l := range [][]byte{text, step, text} {
					line(l)
				}
				return []byte(realResult), nil
			})
			var kinds []string
			req := Request{SessionID: "abc", Prompt: "hi", OnEvent: func(e Event) { kinds = append(kinds, e.Kind) }}
			return context.Background(), c, req, func(t *testing.T, r *Result, err error) {
				if err != nil || r.Answer != "BANANA" {
					t.Fatalf("Query: %v %+v", err, r)
				}
				if strings.Join(kinds, " ") != "text step text" {
					t.Errorf("events %q, want text step text in order", kinds)
				}
			}
		}},
		// The server can die between finishing a turn and recording that it
		// happened, leaving a row that believes in a conversation nothing created.
		{"a resume whose conversation does not exist is retried creating it", fallsBack(false, noConversation+": abc", "--resume", "--session-id")},
		// A first turn cancelled mid-run is never counted, yet it wrote its transcript.
		{"creating a conversation whose id already holds a transcript is retried resuming it", fallsBack(true, "Error: Session ID abc is already in use.", "--session-id", "--resume")},
		{"a fresh request does not retry", func(t *testing.T) (context.Context, *Client, Request, func(*testing.T, *Result, error)) {
			calls := 0
			c := New().WithRunner(func(_ context.Context, _ string, _ []string, _ []string, _ func([]byte)) ([]byte, error) {
				calls++
				return []byte(noConversation), errors.New("exit status 1")
			})
			return context.Background(), c, Request{SessionID: "abc", Prompt: "hi", Fresh: true}, func(t *testing.T, _ *Result, err error) {
				if err == nil {
					t.Error("a failing fresh request reported success")
				}
				if calls != 1 {
					t.Errorf("ran %d times, want 1 — there is nothing to fall back to", calls)
				}
			}
		}},
		{"cancellation is reported as context error", func(t *testing.T) (context.Context, *Client, Request, func(*testing.T, *Result, error)) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			c := New().WithRunner(func(ctx context.Context, _ string, _ []string, _ []string, _ func([]byte)) ([]byte, error) {
				return nil, ctx.Err()
			})
			return ctx, c, Request{SessionID: "abc", Prompt: "hi", Fresh: true}, func(t *testing.T, _ *Result, err error) {
				if !errors.Is(err, context.Canceled) {
					t.Errorf("err = %v, want context.Canceled — a cancelled query is not a Claude failure", err)
				}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, c, req, check := tc.setup(t)

			r, err := c.Query(ctx, req)

			check(t, r, err)
		})
	}
}

func TestTranscriptPathMatchesClaudesLayout(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(t.TempDir(), "dot.test_dir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	got := TranscriptPath(home, dir, "abc-123")

	// Verified against Claude Code 2.1.236: separators, dots and underscores
	// all become dashes, and the path is taken after symlinks are resolved.
	if filepath.Base(got) != "abc-123.jsonl" {
		t.Errorf("base = %q", filepath.Base(got))
	}
	parent := filepath.Base(filepath.Dir(got))
	if strings.ContainsAny(parent, "/._") {
		t.Errorf("escaped directory %q still contains an unescaped character", parent)
	}
	if !strings.HasSuffix(parent, "dot-test-dir") {
		t.Errorf("escaped directory %q does not end with the escaped leaf", parent)
	}
	if !strings.HasPrefix(got, filepath.Join(home, ".claude", "projects")) {
		t.Errorf("path %q is not under the projects directory", got)
	}
}
