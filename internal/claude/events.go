package claude

import "encoding/json"

// Event kinds a running turn produces. Thinking, partial tool input and
// Claude Code's own bookkeeping are not events: a watcher can show nothing
// useful from them.
const (
	// EventText is a piece of the text Claude is writing, as it writes it.
	EventText = "text"
	// EventStep is a tool call Claude has decided on, with its whole input.
	EventStep = "step"
)

// Event is one thing a turn did that a watcher can show. Data is the event's
// JSON body: {"delta"} for text, {"tool", "input"} for a step.
type Event struct {
	Kind string
	Data json.RawMessage
}

type streamLine struct {
	Type  string `json:"type"`
	Event *struct {
		Type  string `json:"type"`
		Delta *struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	} `json:"event"`
	Message *struct {
		Content []struct {
			Type  string          `json:"type"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	} `json:"message"`
}

// Events reads one line of stream-json output. Pure, so each kind of line is
// testable from captured output.
func Events(line []byte) []Event {
	var l streamLine
	if json.Unmarshal(line, &l) != nil {
		return nil
	}
	switch {
	case l.Type == "stream_event" && l.Event != nil && l.Event.Type == "content_block_delta" &&
		l.Event.Delta != nil && l.Event.Delta.Type == "text_delta":
		data, _ := json.Marshal(map[string]string{"delta": l.Event.Delta.Text})
		return []Event{{Kind: EventText, Data: data}}
	case l.Type == "assistant" && l.Message != nil:
		var steps []Event
		for _, block := range l.Message.Content {
			if block.Type != "tool_use" {
				continue
			}
			data, _ := json.Marshal(map[string]any{"tool": block.Name, "input": block.Input})
			steps = append(steps, Event{Kind: EventStep, Data: data})
		}
		return steps
	}
	return nil
}
