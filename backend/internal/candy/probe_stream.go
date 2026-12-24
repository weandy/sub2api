package candy

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

type chatFrame struct {
	ID, Model string
	Error     any
	Choices   []struct {
		Index  *int
		Finish string `json:"finish_reason"`
		Delta  *struct {
			Role, Content, Refusal string
			Tools                  any `json:"tool_calls"`
			Function               any `json:"function_call"`
		}
	}
}

type responseFrame struct {
	Type     string
	Sequence *int   `json:"sequence_number"`
	ID       string `json:"response_id"`
	Item     string `json:"item_id"`
	Index    *int   `json:"output_index"`
	Content  *int   `json:"content_index"`
	Delta    string
	Error    any
	Response *struct {
		ID, Status, Model string
		Error             any
		Output            []struct {
			ID, Type, Role, Status string
			Content                []struct{ Type, Text string }
		}
	}
}

type probeStream struct {
	id, item, model string
	answer          strings.Builder
	stopped, done   bool
	seen            map[int]string
}

func (s *probeStream) chat(data []byte) string {
	if s.done {
		return "conflict"
	}
	if string(data) == "[DONE]" {
		if !s.stopped {
			return "interrupted"
		}
		s.done = true
		return ""
	}
	if s.stopped {
		return "conflict"
	}
	var f chatFrame
	if json.Unmarshal(data, &f) != nil || f.Error != nil {
		return "protocol_error"
	}
	if !identifier.MatchString(f.ID) {
		return "unverified"
	}
	if (s.id != "" && s.id != f.ID) || f.Model != s.model {
		return "mismatch"
	}
	s.id = f.ID
	if len(f.Choices) != 1 {
		return "conflict"
	}
	c := f.Choices[0]
	d := c.Delta
	if c.Index == nil || *c.Index != 0 || d == nil || (d.Role != "" && d.Role != "assistant") {
		return "conflict"
	}
	if d.Refusal != "" || c.Finish == "content_filter" {
		return "refusal"
	}
	if d.Tools != nil || d.Function != nil {
		return "tool"
	}
	switch c.Finish {
	case "":
	case "stop":
		s.stopped = true
	case "length":
		return "truncated"
	default:
		return "tool"
	}
	s.answer.WriteString(d.Content)
	return ""
}

func (s *probeStream) responses(data []byte) string {
	var f responseFrame
	if json.Unmarshal(data, &f) != nil || f.Sequence == nil || f.Error != nil {
		return "protocol_error"
	}
	if prev, ok := s.seen[*f.Sequence]; ok {
		if prev != string(data) {
			return "conflict"
		}
		return ""
	}
	if s.done || *f.Sequence != len(s.seen) {
		return "conflict"
	}
	s.seen[*f.Sequence] = string(data)
	switch f.Type {
	case "response.output_text.delta":
		if !identifier.MatchString(f.ID) || !identifier.MatchString(f.Item) {
			return "unverified"
		}
		if (s.id != "" && s.id != f.ID) || (s.item != "" && s.item != f.Item) ||
			f.Index == nil || *f.Index != 0 || f.Content == nil || *f.Content != 0 {
			return "mismatch"
		}
		s.id, s.item = f.ID, f.Item
		s.answer.WriteString(f.Delta)
	case "response.completed":
		r := f.Response
		if r == nil || r.Error != nil {
			return "protocol_error"
		}
		if !identifier.MatchString(r.ID) {
			return "unverified"
		}
		if (s.id != "" && s.id != r.ID) || s.model != r.Model {
			return "mismatch"
		}
		s.id = r.ID
		if r.Status != "completed" {
			return "truncated"
		}
		if len(r.Output) != 1 {
			return "conflict"
		}
		out := r.Output[0]
		if out.Type != "message" || out.Role != "assistant" {
			return "unverified"
		}
		if out.Status != "completed" || len(out.Content) != 1 || !identifier.MatchString(out.ID) || (s.item != "" && s.item != out.ID) {
			return "conflict"
		}
		part := out.Content[0]
		if part.Type == "refusal" {
			return "refusal"
		}
		if part.Type != "output_text" || (s.item != "" && part.Text != s.answer.String()) {
			return "conflict"
		}
		if s.item == "" {
			s.answer.WriteString(part.Text)
		}
		s.done = true
	case "response.incomplete":
		return "truncated"
	case "response.refusal.delta":
		return "refusal"
	default:
		return "unverified"
	}
	return ""
}

// Accept only the two single-message dialects emitted by the simulator.
func parseProbeStream(protocol, model string, raw []byte) ProbeResult {
	s := probeStream{model: model, seen: make(map[int]string)}
	fail := func(reason string) ProbeResult {
		verdict := "unknown"
		if reason == "interrupted" || reason == "protocol_error" || reason == "empty" {
			verdict = "availability"
		}
		return ProbeResult{Verdict: verdict, Reason: reason, ResponseID: s.id}
	}
	if len(raw) == 0 {
		return fail("empty")
	}
	if len(raw) > 64<<10 {
		return fail("oversize")
	}
	if !utf8.Valid(raw) || (protocol != "responses" && protocol != "chat") {
		return fail("protocol_error")
	}
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	if !bytes.HasSuffix(raw, []byte("\n\n")) {
		return fail("interrupted")
	}
	consume := s.responses
	if protocol == "chat" {
		consume = s.chat
	}
	for _, frame := range bytes.Split(raw[:len(raw)-2], []byte("\n\n")) {
		data, ok := bytes.CutPrefix(frame, []byte("data:"))
		if !ok || bytes.ContainsRune(data, '\n') {
			return fail("protocol_error")
		}
		if reason := consume(bytes.TrimSpace(data)); reason != "" {
			return fail(reason)
		}
	}
	if !s.done {
		return fail("interrupted")
	}
	if s.answer.Len() > 512 {
		return fail("oversize")
	}
	verdict, answer, reason, _ := grade(Sample{Outcome: "complete", Text: s.answer.String()})
	return ProbeResult{Verdict: verdict, Answer: answer, Reason: reason, ResponseID: s.id}
}
