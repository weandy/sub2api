// Package accountprobe decodes visible output for interactive account tests
// and background quality probes. It has no access to account or billing state.
package accountprobe

import (
	"encoding/json"
	"strings"
)

type ChatFrame struct {
	ID, Model string
	Error     any
	Usage     json.RawMessage
	Tier      json.RawMessage `json:"service_tier"`
	Choices   []Choice
}

type Choice struct {
	Index          json.RawMessage
	Finish         string `json:"finish_reason"`
	Delta, Message *Message
}

type Message struct {
	Role, Content, Refusal string
	Tools                  any `json:"tool_calls"`
	Function               any `json:"function_call"`
}

// Chat relays can return one full message instead of streamed deltas.
func (c Choice) Visible(seen bool) string {
	if c.Delta != nil && (seen || strings.TrimSpace(c.Delta.Content) != "" || c.Message == nil) {
		return c.Delta.Content
	}
	if !seen && c.Message != nil {
		return c.Message.Content
	}
	return ""
}

type ResponsePart struct{ Type, Text string }
type ResponseItem struct {
	ID, Type, Role, Status string
	Content                []ResponsePart
}

type ResponseFrame struct {
	Output   *ResponseItem `json:"item"`
	Part     *ResponsePart
	Text     string
	Type     string
	Delta    string
	Error    any
	Response *struct {
		ID, Status, Model string
		OutputText        string `json:"output_text"`
		Error             any
		Output            []ResponseItem
		Usage             json.RawMessage
		Tier              json.RawMessage `json:"service_tier"`
		Reasoning         *struct{ Effort string }
		Incomplete        any `json:"incomplete_details"`
	}
}

func (item ResponseItem) Visible() string {
	if item.Type != "message" {
		return ""
	}
	var text strings.Builder
	for _, part := range item.Content {
		if part.Type == "output_text" {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

func (f ResponseFrame) TerminalText() string {
	if f.Response == nil {
		return ""
	}
	if strings.TrimSpace(f.Response.OutputText) != "" {
		return f.Response.OutputText
	}
	var text strings.Builder
	for _, item := range f.Response.Output {
		text.WriteString(item.Visible())
	}
	return text.String()
}

// ResponsesText forwards deltas immediately, deferring fallback text until
// successful completion. Never echo a second copy of an already streamed answer.
type ResponsesText struct {
	streamed    bool
	done, items strings.Builder
}

func (t *ResponsesText) Consume(f *ResponseFrame) string {
	switch f.Type {
	case "response.output_text.delta":
		t.streamed = t.streamed || strings.TrimSpace(f.Delta) != ""
		return f.Delta
	case "response.output_text.done":
		if !t.streamed {
			t.done.WriteString(f.Text)
		}
	case "response.output_item.done":
		if !t.streamed && t.done.Len() == 0 && f.Output != nil {
			t.items.WriteString(f.Output.Visible())
		}
	case "response.completed", "response.done":
		if !t.streamed {
			if text := f.TerminalText(); strings.TrimSpace(text) != "" {
				return text
			}
			if strings.TrimSpace(t.done.String()) != "" {
				return t.done.String()
			}
			return t.items.String()
		}
	}
	return ""
}
