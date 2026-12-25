package candy

import (
	"bytes"
	"encoding/json"
	"log"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/accountprobe"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
)

type responseFrame struct {
	accountprobe.ResponseFrame
	Sequence *int   `json:"sequence_number"`
	ID       string `json:"response_id"`
	Item     string `json:"item_id"`
	Index    *int   `json:"output_index"`
	Content  *int   `json:"content_index"`
}

type probeStream struct {
	created, outputStarted         bool
	id, item, model, effort        string
	index                          int
	usageFrame, textDone, partDone bool
	tier                           string
	usage                          *ProbeUsage
	invalidUsage                   bool
	visible                        accountprobe.ResponsesText
	answer                         strings.Builder
	stopped, done                  bool
	seen                           map[int]string
	sequenceBase                   int
	modelSeen                      bool
	expected                       *string
	issue                          string
	unnumbered                     bool
}

func (s *probeStream) observeTier(raw json.RawMessage) {
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	var tier string
	if json.Unmarshal(raw, &tier) != nil || !identifier.MatchString(tier) || (s.tier != "" && s.tier != tier) {
		s.invalidUsage = true
		return
	}
	s.tier = tier
}

// Only a terminal frame can certify the full request. In particular, a
// running total on a content delta is never sufficient to release a hold.
func (s *probeStream) captureUsage(frame, raw []byte) {
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	if _, conflict := requestmodel.ConflictingField("application/json", frame); conflict {
		s.invalidUsage = true
		return
	}
	usage := parseProbeUsage(raw)
	if usage == nil {
		s.invalidUsage = true
		return
	}
	usage.Model, usage.Tier = s.model, s.tier
	if s.usage != nil && *s.usage != *usage {
		s.invalidUsage = true
	}
	s.usage = usage
}

// Align with OpenAI gateway token accounting. Cache reads and writes are
// subsets of input, and reasoning is already included in output. Missing or
// contradictory counters leave usage unknown without changing the answer.
func parseProbeUsage(raw []byte) *ProbeUsage {
	type fields map[string]json.RawMessage
	var totals fields
	if json.Unmarshal(raw, &totals) != nil {
		return nil
	}
	valid := true
	details := func(name string) fields {
		var result fields
		if part := totals[name]; part != nil && json.Unmarshal(part, &result) != nil {
			valid = false
		}
		return result
	}
	// Relays sometimes provide both Chat and Responses aliases.
	// Reject inconsistent aliases instead of picking the cheaper value.
	count := func(values ...json.RawMessage) int {
		value := -1
		for _, raw := range values {
			if raw == nil {
				continue
			}
			n, err := strconv.ParseUint(string(raw), 10, 31)
			if err != nil || (value >= 0 && value != int(n)) {
				valid = false
				return 0
			}
			value = int(n)
		}
		return max(value, 0)
	}
	input := count(totals["input_tokens"], totals["prompt_tokens"])
	output := count(totals["output_tokens"], totals["completion_tokens"])
	total := count(totals["total_tokens"])
	in, prompt := details("input_tokens_details"), details("prompt_tokens_details")
	out, completion := details("output_tokens_details"), details("completion_tokens_details")
	read := count(in["cached_tokens"], prompt["cached_tokens"], totals["cache_read_input_tokens"],
		totals["cache_read_tokens"], totals["cached_tokens"], totals["prompt_cache_hit_tokens"])
	write := count(in["cache_write_tokens"], prompt["cache_write_tokens"], in["cache_creation_tokens"],
		prompt["cache_creation_tokens"], totals["cache_write_tokens"], totals["cache_creation_input_tokens"],
		totals["cache_write_input_tokens"], totals["cache_creation_tokens"])
	reasoning := count(out["reasoning_tokens"], completion["reasoning_tokens"])
	// This probe only prices text and aggregate cache writes. Never treat
	// more specific, unpriced token classes as ordinary input or output.
	media := count(in["image_tokens"], prompt["image_tokens"], in["audio_tokens"], prompt["audio_tokens"],
		out["image_tokens"], completion["image_tokens"], out["audio_tokens"], completion["audio_tokens"])
	if media > 0 || (write > 0 && (in["cache_write_tokens_details"] != nil || prompt["cache_write_tokens_details"] != nil)) {
		return nil
	}
	if !valid || input == 0 || output == 0 || read > input || write > input-read || reasoning > output {
		return nil
	}
	if totals["total_tokens"] != nil && int64(total) != int64(input)+int64(output) {
		return nil
	}
	return &ProbeUsage{Input: input - read - write, Output: output, CacheRead: read, CacheWrite: write, Reasoning: reasoning}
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
	var f accountprobe.ChatFrame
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
	s.observeTier(f.Tier)
	if s.stopped {
		if !s.usageFrame && f.Choices != nil && len(f.Choices) == 0 && f.Usage != nil {
			s.usageFrame = true
			s.captureUsage(data, f.Usage)
			return ""
		}
		return "conflict"
	}
	if len(f.Choices) != 1 {
		return "conflict"
	}
	c := f.Choices[0]
	d := c.Delta
	if c.Message != nil {
		if d != nil || s.answer.Len() != 0 || c.Finish == "" {
			return "conflict"
		}
		d = c.Message
	}
	if string(c.Index) != "0" || d == nil || (d.Role != "" && d.Role != "assistant") {
		return "conflict"
	}
	if d.Refusal != "" || c.Finish == "content_filter" {
		s.issue = "refusal"
	} else if d.Tools != nil || d.Function != nil {
		s.issue = "tool"
	}
	if c.Finish != "" {
		s.stopped = true
		s.captureUsage(data, f.Usage)
		switch c.Finish {
		case "stop", "content_filter":
		case "length":
			s.issue = "truncated"
		default:
			s.issue = "tool"
		}
	}
	s.answer.WriteString(c.Visible(s.answer.Len() > 0))
	return ""
}

func (s *probeStream) responses(data []byte) string {
	var f responseFrame
	if json.Unmarshal(data, &f) != nil || f.Error != nil {
		return "protocol_error"
	}
	metadata := false
	switch f.Type {
	case "codex.rate_limits", "response.metadata", "codex.response.metadata", "keepalive", "ping", "response.queued":
		metadata = true
	}
	if s.done {
		return "conflict"
	}
	if f.ID != "" {
		if !identifier.MatchString(f.ID) || s.id != "" && s.id != f.ID {
			return "mismatch"
		}
		s.id = f.ID
	}
	if r := f.Response; r != nil {
		if r.Error != nil {
			return "unverified"
		}
		if r.ID != "" {
			if !identifier.MatchString(r.ID) || s.id != "" && s.id != r.ID {
				return "mismatch"
			}
			s.id = r.ID
		}
		if r.Model != "" {
			if r.Model != s.model {
				return "mismatch"
			}
			s.modelSeen = true
		}
		if r.Reasoning != nil && r.Reasoning.Effort != "" && s.effort != "" && r.Reasoning.Effort != s.effort {
			return "mismatch"
		}
	}
	// Unnumbered keepalives can precede or interrupt numbered output.
	if metadata && f.Sequence == nil {
		return ""
	}
	if f.Sequence == nil {
		if len(s.seen) != 0 {
			return "conflict"
		}
		s.unnumbered = true
	} else {
		seq := *f.Sequence
		if prev, ok := s.seen[seq]; ok {
			if prev != string(data) {
				return "conflict"
			}
			return ""
		}
		if len(s.seen) == 0 && seq == 1 {
			s.sequenceBase = 1
		}
		if s.unnumbered || seq != len(s.seen)+s.sequenceBase {
			return "conflict"
		}
		s.seen[seq] = string(data)
	}
	if metadata {
		return ""
	}
	switch f.Type {
	case "response.created", "response.in_progress":
		if s.outputStarted || (s.created && f.Type == "response.created") || f.Response == nil ||
			(f.Response.Status != "" && f.Response.Status != "in_progress") || len(f.Response.Output) != 0 {
			return "conflict"
		}
		s.created = true
	case "response.output_item.added", "response.output_item.done":
		s.outputStarted = true
		if f.Output == nil {
			return "protocol_error"
		}
		if f.Output.Type == "reasoning" {
			return ""
		}
		if f.Output.Type != "message" || f.Output.Role != "" && f.Output.Role != "assistant" {
			s.issue = "tool"
			return ""
		}
		if reason := s.bind(f.Output.ID, f.Index); reason != "" {
			return reason
		}
		if f.Type == "response.output_item.done" {
			if s.stopped {
				return "conflict"
			}
			s.checkMessage(*f.Output)
			s.stopped = true
		} else if len(f.Output.Content) != 0 {
			return "conflict"
		}
	case "response.content_part.added", "response.content_part.done", "response.output_text.delta", "response.output_text.done":
		s.outputStarted = true
		if reason := s.bind(f.Item, f.Index); reason != "" {
			return reason
		}
		if f.Content != nil && *f.Content != 0 || s.stopped || s.partDone || (s.textDone && f.Type != "response.content_part.done") {
			s.issue = "conflict"
		}
		switch f.Type {
		case "response.output_text.done":
			s.textDone = true
			s.checkText(f.Text)
		case "response.content_part.added", "response.content_part.done":
			s.partDone = f.Type == "response.content_part.done"
			if f.Part == nil || f.Part.Type != "output_text" {
				s.issue = "conflict"
			} else if s.partDone {
				s.checkText(f.Part.Text)
			} else if f.Part.Text != "" {
				s.issue = "conflict"
			}
		}
	case "response.completed", "response.done":
		r := f.Response
		if r == nil || s.id == "" || !s.modelSeen {
			return "unverified"
		}
		if r.Status != "completed" && !(r.Status == "" && f.Type == "response.completed") || r.Incomplete != nil {
			return "truncated"
		}
		found := false
		for i, out := range r.Output {
			if out.Type == "reasoning" {
				continue
			}
			if found {
				s.issue = "conflict"
				break
			}
			if reason := s.bind(out.ID, &i); reason != "" {
				return reason
			}
			s.checkMessage(out)
			found = true
		}
		if r.OutputText != "" {
			s.checkText(r.OutputText)
		}
		s.observeTier(r.Tier)
		s.captureUsage(data, r.Usage)
		s.done = true
	case "response.failed", "error":
		return "protocol_error"
	case "response.incomplete":
		return "truncated"
	case "response.refusal.delta", "response.refusal.done":
		s.outputStarted = true
		s.issue = "refusal"
	case "response.reasoning_summary_part.added", "response.reasoning_summary_part.done", "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done", "response.reasoning_text.delta", "response.reasoning_text.done":
	// Never include private reasoning in the visible answer.
	default:
		return "unverified"
	}
	s.answer.WriteString(s.visible.Consume(&f.ResponseFrame))
	return ""
}

// Some compatible providers omit item metadata. Supplied identifiers and
// indices must still refer to a single message throughout the stream.
func (s *probeStream) bind(id string, index *int) string {
	if id != "" {
		if !identifier.MatchString(id) || s.item != "" && s.item != id {
			return "mismatch"
		}
		s.item = id
	}
	if index != nil {
		if *index < 0 || s.index >= 0 && s.index != *index {
			return "mismatch"
		}
		s.index = *index
	}
	return ""
}

// A disagreement invalidates the answer. Continue to the terminal event so
// the same verified response can still report chargeable tokens.
func (s *probeStream) checkText(text string) {
	if s.expected != nil && *s.expected != text {
		s.issue = "conflict"
	}
	s.expected = &text
}

func (s *probeStream) checkMessage(out accountprobe.ResponseItem) {
	switch {
	case out.Type != "message" || out.Role != "" && out.Role != "assistant":
		s.issue = "tool"
	case out.Status != "" && out.Status != "completed" || len(out.Content) != 1:
		s.issue = "conflict"
	case out.Content[0].Type == "refusal":
		s.issue = "refusal"
	case out.Content[0].Type != "output_text":
		s.issue = "conflict"
	default:
		s.checkText(out.Content[0].Text)
	}
}

const MaxStreamBytes = 256 << 10

func parseProbeStream(protocol, model string, raw []byte) ProbeResult {
	if len(raw) > 64<<10 {
		return ProbeResult{Verdict: "unknown", Reason: "oversize"}
	}
	return ParseProbeStream(protocol, model, "", raw)
}

// ParseProbeStream consumes complete single-answer SSE streams only.
func ParseProbeStream(protocol, model, effort string, raw []byte) ProbeResult {
	s := probeStream{index: -1, model: model, effort: effort, seen: make(map[int]string)}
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
	if len(raw) > MaxStreamBytes {
		return fail("oversize")
	}
	if !utf8.Valid(raw) || (protocol != "responses" && protocol != "chat") {
		return fail("protocol_error")
	}
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	raw = bytes.TrimSpace(raw)
	consume := s.responses
	if protocol == "chat" {
		consume = s.chat
	}
	frames := bytes.Split(raw, []byte("\n\n"))
	for i, frame := range frames {
		var data, event []byte
		for _, line := range bytes.Split(frame, []byte("\n")) {
			line = bytes.TrimSpace(line)
			switch {
			case len(line) == 0, line[0] == ':', bytes.HasPrefix(line, []byte("id:")), bytes.HasPrefix(line, []byte("retry:")):
				continue
			case bytes.HasPrefix(line, []byte("event:")) && event == nil:
				event = bytes.TrimSpace(line[6:])
			case bytes.HasPrefix(line, []byte("data:")) && data == nil:
				data = bytes.TrimSpace(line[5:])
			default:
				return fail("protocol_error")
			}
		}
		if data == nil && event == nil {
			continue
		}
		if len(event) > 0 && string(event) != "message" {
			var meta struct{ Type string }
			if protocol != "responses" || json.Unmarshal(data, &meta) != nil || meta.Type != string(event) {
				return fail("protocol_error")
			}
		}
		// A relay may append the Chat terminator after a complete Responses
		// event. It cannot substitute for terminal output or usage.
		if protocol == "responses" && bytes.Equal(data, []byte("[DONE]")) {
			if !s.done || i != len(frames)-1 {
				return fail("conflict")
			}
			continue
		}
		if reason := consume(data); reason != "" {
			if protocol == "responses" {
				s.logRejectedFrame(i, data, reason)
			}
			return fail(reason)
		}
	}
	if !s.done {
		return fail("interrupted")
	}
	if s.invalidUsage {
		s.usage = nil
	}
	if s.answer.Len() > 512 {
		s.issue = "oversize"
	}
	if s.issue == "" && s.expected != nil && *s.expected != s.answer.String() {
		s.issue = "conflict"
	}
	if s.issue != "" {
		result := fail(s.issue)
		result.Usage = s.usage
		return result
	}
	verdict, answer, reason, _ := grade(Sample{Outcome: "complete", Text: s.answer.String()})
	return ProbeResult{Verdict: verdict, Answer: answer, Reason: reason, ResponseID: s.id, Usage: s.usage}
}

// Keep the diagnostic limited to protocol structure. Never log IDs, text,
// reasoning, model aliases, headers or raw frames.
var probeEventName = regexp.MustCompile(`^response\.[a-z_]{1,32}(\.[a-z_]{1,16})?$`)

func (s *probeStream) logRejectedFrame(index int, data []byte, reason string) {
	var f responseFrame
	valid := json.Unmarshal(data, &f) == nil
	kind := "other"
	if f.Type == "codex.rate_limits" {
		kind = "codex.rate_limits"
	}
	if probeEventName.MatchString(f.Type) {
		kind = f.Type
	}
	sequence := -1
	if f.Sequence != nil {
		sequence = *f.Sequence
	}
	outputs := -1
	if f.Response != nil {
		outputs = len(f.Response.Output)
	}
	log.Printf("candy stream rejected reason=%s frame=%d kind=%s parsed=%t sequence=%d outputs=%d item_id_len=%d bound=%t terminal=%t",
		reason, index, kind, valid, sequence, outputs, len(f.Item), s.item != "", s.done)
}
