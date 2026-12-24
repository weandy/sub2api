package candy

import (
	"bytes"
	"encoding/json"
	"log"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
)

type chatFrame struct {
	ID, Model string
	Error     any
	Usage     json.RawMessage
	Tier      json.RawMessage `json:"service_tier"`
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

type responsePart struct{ Type, Text string }
type responseItem struct {
	ID, Type, Role, Status string
	Content                []responsePart
}

type responseFrame struct {
	Output   *responseItem `json:"item"`
	Part     *responsePart
	Text     string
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
		Output            []responseItem
		Usage             json.RawMessage
		Tier              json.RawMessage `json:"service_tier"`
		Reasoning         *struct{ Effort string }
		Incomplete        any `json:"incomplete_details"`
	}
}

type probeStream struct {
	id, item, model, effort        string
	index                          int
	usageFrame, textDone, partDone bool
	tier                           string
	usage                          *ProbeUsage
	invalidUsage                   bool
	answer                         strings.Builder
	stopped, done                  bool
	seen                           map[int]string
	sequenceBase                   int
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
		s.captureUsage(data, f.Usage)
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
	if json.Unmarshal(data, &f) != nil || f.Error != nil {
		return "protocol_error"
	}
	// A relay may omit numbering for the entire stream. Require its creation
	// event and the same terminal message checks, and reject mixed numbering.
	if !s.unnumbered && len(s.seen) == 0 && f.Sequence == nil && f.Type == "response.created" {
		s.unnumbered = true
	}
	if s.unnumbered {
		if f.Sequence != nil || s.done {
			return "conflict"
		}
	} else {
		if f.Sequence == nil {
			return "protocol_error"
		}
		seq := *f.Sequence
		if prev, ok := s.seen[seq]; ok {
			if prev != string(data) {
				return "conflict"
			}
			return ""
		}
		// Some relays start at 1. A later gap still invalidates the stream.
		if len(s.seen) == 0 && seq == 1 {
			s.sequenceBase = 1
		}
		if s.done || seq != len(s.seen)+s.sequenceBase {
			return "conflict"
		}
		s.seen[seq] = string(data)
	}
	if f.ID != "" {
		if !identifier.MatchString(f.ID) || s.id != "" && s.id != f.ID {
			return "mismatch"
		}
		s.id = f.ID
	}
	if f.Response != nil {
		r := f.Response
		if r.Error != nil || !identifier.MatchString(r.ID) {
			return "unverified"
		}
		if s.id != "" && s.id != r.ID || r.Model != s.model || r.Reasoning != nil && r.Reasoning.Effort != "" && s.effort != "" && r.Reasoning.Effort != s.effort {
			return "mismatch"
		}
		s.id = r.ID
	}
	switch f.Type {
	case "response.created", "response.in_progress":
		if f.Response == nil || f.Response.Status != "in_progress" || len(f.Response.Output) != 0 || s.item != "" {
			return "conflict"
		}
	case "response.output_item.added", "response.output_item.done":
		if f.Output == nil {
			return "protocol_error"
		}
		if f.Output.Type == "reasoning" {
			return ""
		}
		if f.Output.Type != "message" || f.Output.Role != "assistant" {
			return "tool"
		}
		if reason := s.bind(f.Output.ID, f.Index); reason != "" {
			return reason
		}
		if f.Type == "response.output_item.done" {
			return s.final(*f.Output)
		}
		if len(f.Output.Content) != 0 {
			return "conflict"
		}
	case "response.content_part.added", "response.content_part.done", "response.output_text.delta", "response.output_text.done":
		if reason := s.bind(f.Item, f.Index); reason != "" {
			return reason
		}
		if f.Content == nil || *f.Content != 0 || s.stopped || s.partDone || (s.textDone && f.Type != "response.content_part.done") {
			return "conflict"
		}
		switch f.Type {
		case "response.output_text.delta":
			s.answer.WriteString(f.Delta)
		case "response.output_text.done":
			s.textDone = true
			if f.Text != s.answer.String() {
				return "conflict"
			}
		default:
			s.partDone = f.Type == "response.content_part.done"
			if f.Part == nil || f.Part.Type != "output_text" || f.Part.Text != s.answer.String() {
				return "conflict"
			}
		}
	case "response.completed", "response.done":
		r := f.Response
		if r == nil {
			return "protocol_error"
		}
		if r.Status != "completed" || r.Incomplete != nil {
			return "truncated"
		}
		found := false
		for i, out := range r.Output {
			if out.Type == "reasoning" {
				continue
			}
			if found {
				return "conflict"
			}
			if reason := s.bind(out.ID, &i); reason != "" {
				return reason
			}
			if reason := s.final(out); reason != "" {
				return reason
			}
			found = true
		}
		if !found {
			return "unverified"
		}
		s.observeTier(r.Tier)
		s.captureUsage(data, r.Usage)
		s.done = true
	case "response.incomplete":
		return "truncated"
	case "response.refusal.delta", "response.refusal.done":
		return "refusal"
	case "response.reasoning_summary_part.added", "response.reasoning_summary_part.done", "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done", "response.reasoning_text.delta", "response.reasoning_text.done":
	// Never include private reasoning in the visible answer.
	default:
		return "unverified"
	}
	return ""
}

func (s *probeStream) bind(id string, index *int) string {
	if s.id == "" || !identifier.MatchString(id) || index == nil || *index < 0 {
		return "unverified"
	}
	if s.item != "" && (s.item != id || s.index != *index) {
		return "mismatch"
	}
	s.item, s.index = id, *index
	return ""
}
func (s *probeStream) final(out responseItem) string {
	if out.Type != "message" || out.Role != "assistant" {
		return "tool"
	}
	if out.Status != "completed" || len(out.Content) != 1 {
		return "conflict"
	}
	part := out.Content[0]
	if part.Type == "refusal" {
		return "refusal"
	}
	if part.Type != "output_text" {
		return "conflict"
	}
	if s.answer.Len() == 0 && !s.stopped && !s.textDone && !s.partDone {
		s.answer.WriteString(part.Text)
	}
	if part.Text != s.answer.String() {
		return "conflict"
	}
	s.stopped = true
	return ""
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
	s := probeStream{model: model, effort: effort, seen: make(map[int]string)}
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
	if !bytes.HasSuffix(raw, []byte("\n\n")) {
		return fail("interrupted")
	}
	consume := s.responses
	if protocol == "chat" {
		consume = s.chat
	}
	frames := bytes.Split(raw[:len(raw)-2], []byte("\n\n"))
	for i, frame := range frames {
		if len(frame) == 0 || (frame[0] == ':' && !bytes.ContainsRune(frame, '\n')) {
			continue
		}
		if bytes.HasPrefix(frame, []byte("event:")) {
			event, rest, ok := bytes.Cut(frame, []byte("\n"))
			var meta struct{ Type string }
			if !ok || protocol != "responses" || !bytes.HasPrefix(rest, []byte("data:")) || json.Unmarshal(rest[5:], &meta) != nil || meta.Type != strings.TrimSpace(string(event[6:])) {
				log.Printf("candy stream rejected reason=event_header frame=%d", i)
				return fail("protocol_error")
			}
			frame = rest
		}
		data, ok := bytes.CutPrefix(frame, []byte("data:"))
		if !ok || bytes.ContainsRune(data, '\n') {
			log.Printf("candy stream rejected reason=frame_shape frame=%d data=%t", i, ok)
			return fail("protocol_error")
		}
		data = bytes.TrimSpace(data)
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
	if s.answer.Len() > 512 {
		return fail("oversize")
	}
	verdict, answer, reason, _ := grade(Sample{Outcome: "complete", Text: s.answer.String()})
	if s.invalidUsage {
		s.usage = nil
	}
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
