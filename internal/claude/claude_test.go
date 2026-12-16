package claude

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Argv is a value, so what gets run is asserted without Claude installed. The
// payloads below are real output captured from Claude Code 2.1.236 — a
// simplified fixture would pass while being wrong about the shape.

func TestArgs(t *testing.T) {
	const streamed = "--output-format stream-json --verbose --include-partial-messages"
	for _, tc := range []struct {
		req            Request
		want, unwanted []string
	}{
		{Request{SessionID: "abc", Prompt: "hi", Fresh: true}, []string{"--session-id abc", streamed, "-p "}, []string{"--resume"}},
		{Request{SessionID: "abc", Prompt: "hi"}, []string{"--resume abc", streamed, "-p "}, []string{"--session-id"}},
		// --system-prompt would discard the box's own CLAUDE.md.
		{Request{SessionID: "a", Prompt: "hi", SystemPrompt: "be terse"}, []string{"--append-system-prompt be terse"}, []string{" --system-prompt "}},
		{Request{SessionID: "a", Prompt: "hi"}, []string{"--permission-mode " + DefaultPermissionMode}, []string{"append-system-prompt", "--model", "--effort"}},
		{Request{SessionID: "a", Prompt: "hi", PermissionMode: AcceptEdits}, []string{"--permission-mode acceptEdits"}, nil},
		{Request{SessionID: "a", Prompt: "hi", PermissionMode: Manual}, []string{"--permission-mode manual"}, nil},
		{Request{SessionID: "a", Prompt: "hi", Model: "opus", Effort: XHigh}, []string{"--model opus", "--effort xhigh"}, nil},
	} {
		got := strings.Join(Args(tc.req), " ")
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("Args(%+v) = %q, missing %q", tc.req, got, w)
			}
		}
		for _, u := range tc.unwanted {
			if strings.Contains(got, u) {
				t.Errorf("Args(%+v) = %q, must not contain %q", tc.req, got, u)
			}
		}
	}
}

// A dash-leading prompt would otherwise be read as a flag.
func TestPromptGoesAfterASeparator(t *testing.T) {
	if args := Args(Request{SessionID: "a", Prompt: "--not-a-flag"}); args[len(args)-1] != "--not-a-flag" || args[len(args)-2] != "--" {
		t.Errorf("args %v do not end with `-- <prompt>`", args)
	}
}

func TestValidation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		valid   func(string) bool
		ok, bad []string
	}{
		{"ValidPermissionMode", ValidPermissionMode,
			[]string{"", AcceptEdits, Auto, BypassPermissions, Manual},
			[]string{"yolo", "bypass", "BypassPermissions"}},
		{"ValidEffort", ValidEffort,
			[]string{"", Low, Medium, High, XHigh, Max},
			[]string{"extreme", "XHIGH", "1", "high "}},
		// --model takes its value before the "--" that ends option parsing, so a
		// name that reads as a flag would reach claude as an argument.
		{"ValidModel", ValidModel,
			[]string{"", "opus", "sonnet", "claude-fable-5", "opus[1m]", "sonnet[1m]"},
			[]string{"--dangerously-skip-permissions", "-p", "opus --effort max", "opus;rm -rf /", "opus\nsonnet"}},
	} {
		for want, in := range map[bool][]string{true: tc.ok, false: tc.bad} {
			for _, v := range in {
				if tc.valid(v) != want {
					t.Errorf("%s(%q) = %v, want %v", tc.name, v, !want, want)
				}
			}
		}
	}
}

// Captured from Claude Code 2.1.236.
const realResult = `{"is_error":false,"duration_api_ms":0,"num_turns":1,"session_id":"11111111-1111-1111-1111-111111111111","usage":{"output_tokens":3},"subtype":"success","result":"BANANA","type":"result","duration_ms":2100}`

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

func TestParse(t *testing.T) {
	banana := &Result{Answer: "BANANA", SessionID: "11111111-1111-1111-1111-111111111111", Turns: 1, DurationMS: 2100}
	stream := &Result{Answer: "The content of a.txt is just one line: `hello`.", SessionID: "3404cd0c-f9de-41cc-80d7-9d9164a5582c", Turns: 2, DurationMS: 2982}
	for _, tc := range []struct {
		name string
		out  []byte
		want *Result // nil: an error, not an empty answer
	}{
		{"a result", []byte(realResult), banana},
		{"noise before the object", []byte("some warning on stderr\n" + realResult), banana},
		// Claude announces the model it resolved first, so print mode can emit two
		// top-level objects; the result is the last.
		{"a model announcement first", []byte(`{"model":"claude-sonnet-5-5","query_source":"sdk"}` + "\n" + realResult), banana},
		{"a whole stream", captured(t), stream},
		// stderr shares the pipe, so a line of it can land anywhere in the stream.
		{"a stray line mid-stream", bytes.Replace(captured(t), []byte("\n"), []byte("\nclaude: something on stderr\n"), 1), stream},
		{"a stray line after the result", []byte(realResult + "\ncleanup notice on stderr\n"), banana},
		// A locally handled command spends no tokens and forks a new id while
		// reporting success; deciding what that means is the caller's job.
		{"a locally handled command", []byte(`{"is_error":false,"num_turns":0,"duration_api_ms":0,"session_id":"918dc472-621c-464f-8d7f-2ceec3b10615","subtype":"success","result":"","type":"result","duration_ms":21}`),
			&Result{SessionID: "918dc472-621c-464f-8d7f-2ceec3b10615", DurationMS: 21}},
		{"garbage", []byte("total nonsense"), nil},
	} {
		r, err := Parse(tc.out)
		if (err != nil) != (tc.want == nil) || err == nil && *r != *tc.want {
			t.Errorf("Parse(%s) = %+v, %v; want %+v", tc.name, r, err, tc.want)
		}
	}
}

func TestStreamLinesBecomeEvents(t *testing.T) {
	lines := bytes.Split(captured(t), []byte("\n")) // rows index the fixture's lines
	for _, tc := range []struct {
		name string
		line []byte
		want string
	}{
		{"a text delta", lines[12], `text {"delta":"Reading"}`},
		{"a tool call, with its whole input", lines[21], `step {"input":{"file_path":"/tmp/probe/a.txt"},"tool":"Read"}`},
		{"thinking", lines[5], ""},
		{"partial tool input", lines[20], ""},
		{"the init line", lines[0], ""},
		{"a rate limit notice", lines[25], ""},
		{"the result", lines[37], ""},
		{"a line that is not JSON", []byte("Warning: something on stderr"), ""},
	} {
		var got []string
		for _, e := range Events(tc.line) {
			got = append(got, e.Kind+" "+string(e.Data))
		}
		if strings.Join(got, "|") != tc.want {
			t.Errorf("Events(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestQueryHandsEachEventToTheCallerInOrderAndStderrApart(t *testing.T) {
	lines := bytes.Split(captured(t), []byte("\n"))
	const warning = `[claude-code:unrecognized_model] {"model":"claude-sonnet-5-5","query_source":"sdk"}`
	c := New().WithRunner(func(_ context.Context, _ string, _ []string, _ []string, line, stderr func([]byte)) ([]byte, error) {
		line(lines[12])
		stderr([]byte(warning))
		line(lines[21])
		line(lines[12])
		return []byte(realResult), nil
	})
	var kinds, said []string
	r, err := c.Query(context.Background(), Request{
		SessionID: "abc", Prompt: "hi",
		OnEvent:  func(e Event) { kinds = append(kinds, e.Kind) },
		OnStderr: func(l []byte) { said = append(said, string(l)) },
	})
	if err != nil || r.Answer != "BANANA" || strings.Join(kinds, " ") != "text step text" || strings.Join(said, "|") != warning {
		t.Errorf("Query = %+v, %v with events %q and stderr %q; want BANANA after text step text, and the warning", r, err, kinds, said)
	}
}

// scripted answers each run with the next output, failing unless it is the
// result; seen collects each run's args.
func scripted(outputs ...string) (c *Client, seen *[]string) {
	seen = new([]string)
	return New().WithRunner(func(_ context.Context, _ string, args []string, _ []string, _, _ func([]byte)) ([]byte, error) {
		*seen = append(*seen, strings.Join(args, " "))
		if out := outputs[len(*seen)-1]; out != realResult {
			return []byte(out), errors.New("exit status 1")
		}
		return []byte(realResult), nil
	}), seen
}

func TestQueryRetriesWithTheOtherFlag(t *testing.T) {
	for _, tc := range []struct {
		fresh                 bool
		refused, first, retry string
	}{
		// The server can die between finishing a turn and recording it, leaving a
		// row that believes in a conversation nothing created.
		{false, noConversation + ": abc", "--resume", "--session-id"},
		// A first turn cancelled mid-run is never counted, yet it wrote its transcript.
		{true, "Error: Session ID abc is already in use.", "--session-id", "--resume"},
	} {
		c, seen := scripted(tc.refused, realResult)
		r, err := c.Query(context.Background(), Request{SessionID: "abc", Prompt: "hi", Fresh: tc.fresh})
		if err != nil || r.Answer != "BANANA" || len(*seen) != 2 || !strings.Contains((*seen)[0], tc.first) || !strings.Contains((*seen)[1], tc.retry) {
			t.Errorf("fresh=%v refused %q: Query = %+v, %v after runs %q; want BANANA after %s then %s", tc.fresh, tc.refused, r, err, *seen, tc.first, tc.retry)
		}
	}
}

func TestAFreshRequestDoesNotRetry(t *testing.T) {
	c, seen := scripted(noConversation)
	if _, err := c.Query(context.Background(), Request{SessionID: "abc", Prompt: "hi", Fresh: true}); err == nil || len(*seen) != 1 {
		t.Errorf("err = %v after %d runs, want a failure after 1", err, len(*seen))
	}
}

// A cancelled query is not a Claude failure.
func TestCancellationIsReportedAsContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := New().WithRunner(func(ctx context.Context, _ string, _ []string, _ []string, _, _ func([]byte)) ([]byte, error) {
		return nil, ctx.Err()
	})
	if _, err := c.Query(ctx, Request{SessionID: "abc", Prompt: "hi", Fresh: true}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// Verified against Claude Code 2.1.236: separators, dots and underscores all
// become dashes, and the path is taken after symlinks are resolved.
func TestTranscriptPathMatchesClaudesLayout(t *testing.T) {
	home, dir := t.TempDir(), filepath.Join(t.TempDir(), "dot.test_dir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	got := TranscriptPath(home, dir, "abc-123")
	parent := filepath.Base(filepath.Dir(got))
	if filepath.Base(got) != "abc-123.jsonl" || strings.ContainsAny(parent, "/._") || !strings.HasSuffix(parent, "dot-test-dir") ||
		!strings.HasPrefix(got, filepath.Join(home, ".claude", "projects")) {
		t.Errorf("TranscriptPath = %q, want <home>/.claude/projects/<escaped dir ending dot-test-dir>/abc-123.jsonl", got)
	}
}
