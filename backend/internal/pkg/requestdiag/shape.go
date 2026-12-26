package requestdiag

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"time"
)

const (
	instructions = iota
	text
	image
	file
	reference
	schema
	call
	result
	reasoning
	other
	categories
)

var names = [categories]string{"instructions", "text", "inline_image", "inline_file", "reference", "tool_schema", "tool_call", "tool_result", "reasoning", "other"}

type Bucket struct {
	Count string `json:"count"`
	Bytes string `json:"bytes"`
}

func sizeBucket(n int) string {
	switch {
	case n == 0:
		return "0"
	case n <= 1000:
		return "0-1KB"
	case n <= 16000:
		return "1-16KB"
	case n <= 256000:
		return "16-256KB"
	case n <= 1000000:
		return "256KB-1MB"
	case n <= 5000000:
		return "1-5MB"
	case n <= 10000000:
		return "5-10MB"
	case n <= 20000000:
		return "10-20MB"
	default:
		return ">20MB"
	}
}

func countBucket(n int) string {
	switch {
	case n == 0:
		return "0"
	case n == 1:
		return "1"
	case n <= 4:
		return "2-4"
	case n <= 16:
		return "5-16"
	case n <= 64:
		return "17-64"
	default:
		return "65+"
	}
}

func shapeRate(n int, large float64) float64 {
	switch {
	case n <= 1_000_000:
		return 0.001
	case n <= 5_000_000:
		return 0.005
	case n <= 10_000_000:
		return 0.02
	default:
		return large
	}
}

var scanSlot = make(chan struct{}, 1)

// ObserveShape runs synchronously on an already validated, unmodified input.
// No raw spans can escape the call. Diagnostics must never reject a request.
func (d *Trace) ObserveShape(body []byte, original bool) {
	// A composite route can validate and rewrite the model before the handler.
	// Only the first validated document is eligible, even after a skipped scan.
	if d == nil || !d.sampleShape {
		return
	}
	if d.shapeSeen {
		return
	}
	d.shapeSeen = true
	rate := shapeRate(d.decoded, d.largeRate)
	d.report.ShapeRate = rate
	if !original || len(body) != d.decoded {
		d.report.ShapeStatus = "changed"
		return
	}
	if d.draw >= rate {
		d.report.ShapeStatus = "unsampled"
		return
	}
	d.report.ShapeTrigger = "sample"
	d.collectShape(body)
}

// MarkShapeRewrite is called only at the composite model rewrite site.
func (d *Trace) MarkShapeRewrite() {
	if d != nil && d.report.ShapeStatus == "unsampled" {
		d.report.ShapeStatus = "changed"
	}
}

// Retry only an unsampled original, never a rewritten body or failed scan.
func (d *Trace) FailureShape(body []byte, original bool) (string, *Structure) {
	if d == nil || !d.sampleShape {
		return "disabled", nil
	}
	if d.report.ShapeStatus == "unsampled" {
		d.report.ShapeTrigger = "failure"
		d.report.ShapeRate = 1
		if !original || len(body) != d.decoded {
			d.report.ShapeStatus = "changed"
		} else {
			d.collectShape(body)
		}
	}
	return d.report.ShapeStatus, d.report.Structure
}

// ObserveSessionInput fills gaps between random shape samples. Only keep
// in-memory item fingerprints, never increase the detailed logging rate.
func (d *Trace) ObserveSessionInput(body []byte, original bool) {
	if d == nil || !d.sampleShape || !original || d.report.ShapeStatus != "unsampled" ||
		len(body) != d.decoded || len(body) > 64<<20 || d.report.ShapeRate <= 0 {
		return
	}
	select {
	case scanSlot <- struct{}{}:
		defer func() { <-scanSlot }()
	default:
		return
	}
	start := time.Now()
	defer d.Add("shape_scan", start)
	defer func() {
		if recover() != nil {
			d.sample = nil
		}
	}()
	sample := &inputSample{}
	deadline := start.Add(10 * time.Millisecond)
	_, status := inspectSample(body, deadline, nil, sample)
	if status == "ok" && len(sample.items) <= 2048 && time.Now().Before(deadline) {
		d.sample = sample
	}
}

func (d *Trace) collectShape(body []byte) {
	if len(body) > 64<<20 {
		d.report.ShapeStatus = "size"
		return
	}
	select {
	case scanSlot <- struct{}{}:
		defer func() { <-scanSlot }()
	default:
		d.report.ShapeStatus = "busy"
		return
	}
	start := time.Now()
	defer d.Add("shape_scan", start)
	defer func() {
		if recover() != nil {
			d.report.ShapeStatus = "invalid"
			d.report.Shape = nil
			d.report.Structure = nil
		}
	}()
	summary := &Structure{Size: sizeBucket(len(body))}
	sample := &inputSample{}
	counts, status := inspectSample(body, start.Add(25*time.Millisecond), summary, sample)
	d.report.ShapeStatus = status
	if status != "ok" {
		return
	}
	if len(sample.items) <= 2048 {
		d.sample = sample
	}
	d.report.Structure = summary
	d.report.Shape = make(map[string]Bucket, categories)
	for i, v := range counts {
		if v.bytes > 0 || v.count > 0 {
			d.report.Shape[names[i]] = Bucket{countBucket(v.count), sizeBucket(v.bytes)}
		}
	}
}

type counter struct{ count, bytes int }
type totals [categories]counter

func (t *totals) add(kind, n int) {
	t[kind].count++
	t[kind].bytes += n
}

// The gateway has already validated JSON. Walk only known containers and skip
// every opaque value by span, including escaped tool output and inline media.
type scanner struct {
	sample                      *inputSample
	b                           []byte
	pos, nextCheck              int
	deadline                    time.Time
	status                      string
	summary                     *Structure
	pairs                       map[string]pairCounts
	order                       []byte
	encryptedBytes, outputBytes int
}

func scanShape(b []byte, deadline time.Time) (totals, string) {
	return inspectShape(b, deadline, nil)
}

func inspectShape(b []byte, deadline time.Time, summary *Structure) (totals, string) {
	return inspectSample(b, deadline, summary, nil)
}

func inspectSample(b []byte, deadline time.Time, summary *Structure, sample *inputSample) (totals, string) {
	s := scanner{b: b, deadline: deadline, summary: summary, sample: sample}
	var t totals
	s.space()
	if s.peek() != '{' {
		return t, "invalid"
	}
	s.pos++
	for s.more('}') {
		key := s.label()
		s.take(':')
		start := s.pos
		switch string(key) {
		case "previous_response_id":
			if summary != nil {
				summary.HasPreviousResponseID = s.nonemptyString()
			}
			s.skip()
		case "instructions":
			s.skip()
			t.add(instructions, s.pos-start)
		case "tools", "input":
			if s.peek() == '[' {
				s.pos++
				for s.more(']') {
					if string(key) == "tools" {
						begin := s.pos
						s.skip()
						t.add(schema, s.pos-begin)
						if summary != nil {
							summary.Tools++
							if summary.Tools > 16384 {
								s.fail("item_limit")
							}
						}
					} else {
						s.item(&t, true)
					}
				}
			} else if string(key) == "input" && s.peek() == '{' {
				s.item(&t, true)
			} else if string(key) == "input" && s.peek() == '"' {
				if summary != nil {
					summary.InputItems++
				}
				s.skip()
				t.add(text, s.pos-start)
			} else {
				s.skip()
				t[other].count++
			}
			if sample != nil && s.status == "" {
				if string(key) == "tools" {
					sample.tools = maphash.Bytes(observationSeed, s.b[start:s.pos])
				} else if s.b[start] == '"' {
					sample.add(s.b[start:s.pos])
				}
			}
		default:
			s.skip()
			t[other].count++
		}
	}
	if s.status != "" {
		return totals{}, s.status
	}
	s.space()
	if s.status != "" {
		return totals{}, s.status
	}
	if s.pos != len(b) {
		return totals{}, "invalid"
	}
	remaining := len(b)
	for _, v := range t[:other] {
		remaining -= v.bytes
	}
	if remaining < 0 {
		return totals{}, "invalid"
	}
	t[other].bytes = remaining
	if sample != nil {
		sample.toolBytes = t[result].bytes
	}
	if summary != nil {
		s.finishStructure()
		s.checkDeadline()
		if s.status != "" {
			return totals{}, s.status
		}
	}
	return t, "ok"
}

func (s *scanner) item(t *totals, allowMessage bool) {
	start := s.pos
	if allowMessage && s.sample != nil {
		defer func() {
			if s.status == "" {
				s.sample.add(s.b[start:s.pos])
			}
		}()
	}
	if allowMessage && s.summary != nil {
		s.summary.InputItems++
		if s.summary.InputItems > 16384 {
			s.fail("item_limit")
			return
		}
	}
	if s.peek() != '{' {
		kind := other
		if s.peek() == '"' {
			kind = text
		}
		s.skip()
		t.add(kind, s.pos-start)
		return
	}
	s.pos++
	var typ, role, callID, itemID []byte
	var named bool
	var encrypted, output int
	var content totals
	var inline, hasContent bool
	for s.more('}') {
		key := s.label()
		s.take(':')
		switch string(key) {
		case "type":
			typ = s.label()
		case "call_id", "id":
			if !allowMessage || s.summary == nil {
				s.skip()
				continue
			}
			begin := s.pos
			id := bytes.TrimSpace(s.label())
			if s.pos-begin > 128 {
				s.fail("id_limit")
			}
			if string(key) == "call_id" {
				callID = id
			} else {
				itemID = id
			}
		case "name":
			named = s.nonemptyString()
			s.skip()
		case "encrypted_content":
			begin := s.pos
			present := s.nonemptyString()
			s.skip()
			if present {
				encrypted = s.pos - begin
			}
		case "output":
			begin := s.pos
			s.skip()
			output = s.pos - begin
		case "role":
			role = s.label()
		case "content":
			if !allowMessage {
				s.skip()
				continue
			}
			hasContent = true
			if s.peek() == '[' {
				s.pos++
				for s.more(']') {
					s.item(&content, false)
				}
			} else if s.peek() == '"' {
				begin := s.pos
				s.skip()
				content.add(text, s.pos-begin)
			} else {
				s.skip()
				content[other].count++
			}
		case "file_data", "image_url", "file_url":
			inline = inline || (s.peek() == '"' && (string(key) == "file_data" || bytes.HasPrefix(s.b[s.pos:], []byte("\"data:"))))
			s.skip()
		default:
			s.skip()
		}
	}
	if allowMessage && s.summary != nil {
		s.observeItem(string(typ), callID, itemID, named, encrypted, output)
	}
	// Resolve the item after its closing brace. type and role can follow content.
	kind := other
	switch string(typ) {
	case "message", "":
		if allowMessage && hasContent {
			if string(role) == "system" || string(role) == "developer" {
				content[instructions] = content[text]
				content[text] = counter{}
			}
			for i, v := range content {
				t[i].bytes += v.bytes
				t[i].count += v.count
			}
			return
		}
	case "input_text", "output_text", "text":
		kind = text
	case "input_image", "image_url":
		kind = reference
		if inline {
			kind = image
		}
	case "input_file", "file":
		kind = reference
		if inline {
			kind = file
		}
	case "item_reference":
		kind = reference
	case "tool_call", "mcp_tool_call", "tool_search_call", "function_call", "custom_tool_call", "computer_call", "web_search_call", "file_search_call", "local_shell_call", "mcp_call":
		kind = call
	case "mcp_tool_call_output", "tool_search_output", "function_call_output", "custom_tool_call_output", "computer_call_output", "local_shell_call_output", "tool_result":
		kind = result
	case "reasoning", "compaction":
		kind = reasoning
	}
	t.add(kind, s.pos-start)
}

// Consume whitespace only at delimiters. The item and label readers start
// directly on the value, which keeps dense arrays of small objects cheap.
func (s *scanner) space() {
	for s.pos < len(s.b) && s.b[s.pos] <= ' ' {
		if !s.check() {
			return
		}
		s.pos++
	}
}

func (s *scanner) peek() byte {
	if s.pos >= len(s.b) || s.status != "" {
		return 0
	}
	return s.b[s.pos]
}

func (s *scanner) take(ch byte) {
	s.space()
	if s.peek() != ch {
		s.fail("invalid")
		return
	}
	s.pos++
	s.space()
}

func (s *scanner) fail(reason string) {
	if s.status == "" {
		s.status = reason
	}
}

func (s *scanner) more(end byte) bool {
	s.space()
	switch s.peek() {
	case end:
		s.pos++
		return false
	case ',':
		s.pos++
		s.space()
	case 0:
		s.fail("invalid")
		return false
	}
	return s.check()
}

func (s *scanner) check() bool {
	if s.pos >= s.nextCheck {
		s.checkDeadline()
	}
	return s.status == ""
}

func (s *scanner) checkDeadline() {
	s.nextCheck = s.pos + 64*1024
	if time.Now().After(s.deadline) {
		s.fail("timeout")
	}
}

// Only short labels are decoded. Untrusted keys and discriminator values
// never become output labels.
func (s *scanner) label() []byte {
	if s.peek() != '"' {
		s.skip()
		return nil
	}
	start := s.pos
	s.quoted()
	if s.status != "" || s.pos-start > 128 {
		return nil
	}
	raw := s.b[start:s.pos]
	if bytes.IndexByte(raw, '\\') < 0 {
		return raw[1 : len(raw)-1]
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		s.fail("invalid")
	}
	return []byte(value)
}

func (s *scanner) quoted() {
	s.pos++
	for s.pos < len(s.b) && s.check() {
		end := min(len(s.b), s.pos+64*1024)
		i := bytes.IndexByte(s.b[s.pos:end], '"')
		if i < 0 {
			s.pos = end
			continue
		}
		s.pos += i
		quote := s.pos
		s.pos++
		if s.b[quote-1] != '\\' {
			return
		}
		backslashes := 0
		for j := quote - 1; j >= 0 && s.b[j] == '\\'; j-- {
			backslashes++
			if backslashes%65536 == 0 && time.Now().After(s.deadline) {
				s.fail("timeout")
				return
			}
		}
		if backslashes%2 == 0 {
			return
		}
	}
	s.fail("invalid")
}

func (s *scanner) skip() {
	if s.pos < len(s.b) && s.b[s.pos] == '"' {
		s.quoted()
		return
	}
	depth := 0
	for s.pos < len(s.b) && s.check() {
		switch s.b[s.pos] {
		case '"':
			s.quoted()
		case '{', '[':
			depth++
			if depth > 64 {
				s.fail("depth")
				return
			}
			s.pos++
		case '}', ']':
			if depth == 0 {
				return
			}
			depth--
			s.pos++
			if depth == 0 {
				return
			}
		case ',':
			if depth == 0 {
				return
			}
			s.pos++
		default:
			if depth == 0 && s.b[s.pos] <= ' ' {
				return
			}
			s.pos++
		}
	}
}
