package service

import (
	"context"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requestdiag"
	"github.com/tidwall/gjson"
)

// Keep the diagnostic milestones independent of the configured billing TTFT.
// A comment or event: line alone is not a completed SSE data frame.
type sseDiagnostics struct {
	trace                                *requestdiag.Trace
	pending, frame, semantic, text, tool bool
	contentLine, queued, flushed, hasGap bool
	first, last                          time.Time
	maxGap                               time.Duration
	gaps, heartbeats                     int
	state                                string
	startup                              requestdiag.StreamStartup
	previous                             time.Time
	previousKind                         string
}

func (s *sseDiagnostics) recordGap(gap time.Duration) {
	ms := gap.Milliseconds()
	if s.startup.MaxGapMS == nil || ms > *s.startup.MaxGapMS {
		s.startup.MaxGapMS, s.startup.After = &ms, s.previousKind
	}
}

func (s *sseDiagnostics) filtered(run *emptyHeartbeatRun) {
	if run == nil || !s.first.IsZero() {
		return
	}
	s.beforeOutput("keepalive", run.first)
	if run.count > 1 {
		s.startup.Heartbeats += run.count - 1
		s.recordGap(run.longest)
		if run.last.After(s.previous) {
			s.previous = run.last
		}
	}
}

// Upstream SSE data and comment lines are observed before forwarding.
// Freeze the interval at first output, including the gap leading up to it.
func (s *sseDiagnostics) beforeOutput(kind string, now time.Time) {
	if s.trace == nil || !s.first.IsZero() {
		return
	}
	if !s.previous.IsZero() {
		// A queued line can be processed after the scanner saw a heartbeat.
		if now.Before(s.previous) {
			now = s.previous
		}
		s.recordGap(now.Sub(s.previous))
	}
	s.previous = now
	switch kind {
	case "response.created":
		s.trace.Mark("first_created")
		s.previousKind = "created"
	case "response.in_progress":
		s.trace.Mark("first_progress")
		s.previousKind = "progress"
	case "keepalive", "ping":
		s.trace.MarkAt("first_heartbeat", now)
		s.startup.Heartbeats++
		s.previousKind = "heartbeat"
	case "response.reasoning_text.delta", "response.reasoning_summary_text.delta",
		"response.reasoning_text.done", "response.reasoning_summary_text.done",
		"response.reasoning_summary_part.added", "response.reasoning_summary_part.done":
		s.previousKind = "reasoning"
	default:
		s.previousKind = "other"
	}
}

func (s *sseDiagnostics) finishFrame() {
	if s.pending && !s.frame {
		s.trace.Mark("first_frame")
		s.frame = true
	}
}

func (s *sseDiagnostics) observe(kind, data string) {
	s.contentLine = false
	if s.trace == nil {
		return
	}
	data = strings.TrimSpace(data)
	if data == "" {
		return
	}
	s.pending = true
	if s.first.IsZero() {
		s.beforeOutput(kind, time.Now())
	}
	switch kind {
	case "keepalive":
		s.heartbeats++
	case "response.reasoning_text.delta", "response.reasoning_summary_text.delta", "response.reasoning_text.done", "response.reasoning_summary_text.done",
		"response.reasoning_summary_part.added", "response.reasoning_summary_part.done":
		if openAIStreamDataStartsVisibleOutput(data, kind) {
			s.trace.Mark("first_reasoning")
			if s.first.IsZero() {
				s.startup.Reasoning = true
			}
		}
	case "response.failed", "error":
		s.state = "failed"
	case "response.cancelled", "response.canceled":
		s.state = "canceled"
	case "response.incomplete":
		s.state = "incomplete"
	case "response.completed", "response.done":
		s.state = "completed"
	}
	if data == "[DONE]" && s.state == "" {
		s.state = "done"
	}
	hadText, hadTool := s.text, s.tool
	if !s.semantic && openAIStreamDataStartsSemanticTTFT(data, kind) {
		s.trace.Mark("first_semantic")
		s.semantic = true
	}
	switch kind {
	case "response.output_item.added", "response.output_item.done":
		s.observeItem(gjson.Get(data, "item"), kind == "response.output_item.added")
	case "response.completed", "response.done":
		if s.text && s.tool {
			break
		}
		gjson.Get(data, "response.output").ForEach(func(_, item gjson.Result) bool {
			s.observeItem(item, false)
			return !s.text || !s.tool
		})
	}
	if !s.text {
		switch kind {
		case "response.output_text.delta":
			s.text = gjson.Get(data, "delta").String() != ""
		case "response.output_text.done":
			s.text = gjson.Get(data, "text").String() != ""
		case "response.content_part.added", "response.content_part.done":
			s.text = gjson.Get(data, "part.type").String() == "output_text" && gjson.Get(data, "part.text").String() != ""
		}
		if s.text {
			s.trace.Mark("first_text")
		}
	}
	if !s.tool {
		switch kind {
		case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
			s.tool = gjson.Get(data, "delta").String() != ""
		case "response.function_call_arguments.done":
			s.tool = gjson.Get(data, "arguments").String() != ""
		case "response.custom_tool_call_input.done":
			s.tool = gjson.Get(data, "input").String() != ""
		}
		if s.tool {
			s.trace.Mark("first_tool")
		}
	}
	content := (!hadText && s.text) || (!hadTool && s.tool)
	if !content && (kind == "response.output_text.delta" || kind == "response.function_call_arguments.delta" || kind == "response.custom_tool_call_input.delta") {
		content = gjson.Get(data, "delta").String() != ""
	}
	if content {
		s.content(time.Now())
	}
}

// Measure actual content progress; metadata, heartbeats and repeated done
// payloads cannot end a silence interval.
func (s *sseDiagnostics) content(now time.Time) {
	s.contentLine = true
	if s.first.IsZero() {
		s.startup.Frame, s.startup.Text, s.startup.Tool = s.frame, s.text, s.tool
		s.first = now
		s.trace.Mark("first_visible_output")
	} else {
		s.hasGap = true
		gap := now.Sub(s.last)
		if gap > s.maxGap {
			s.maxGap = gap
		}
		if gap >= 5*time.Second {
			s.gaps++
		}
	}
	s.last = now
}

func (s *sseDiagnostics) wroteContentLine() {
	if s.contentLine {
		s.queued = true
	}
	s.contentLine = false
}

func (s *sseDiagnostics) flushedOutput() {
	if s.queued && !s.flushed {
		s.trace.Mark("first_content_flush")
		s.flushed = true
	}
}

func (s *sseDiagnostics) finish(ctx context.Context, disconnected bool, tokens int, streamErr error) {
	if s.trace == nil {
		return
	}
	state := s.state
	switch {
	case state == "failed" || state == "incomplete" || state == "canceled" || state == "timeout":
	case ctx.Err() != nil && state != "completed" && state != "done":
		state = "canceled"
	case streamErr != nil && state != "eof":
		state = "error"
	case state == "":
		state = "eof"
	}
	var rate *float64
	// Total reported output (including reasoning) over the active stream.
	if (state == "completed" || state == "done") && tokens > 0 && !s.first.IsZero() {
		if elapsed := time.Since(s.first); elapsed >= 100*time.Millisecond {
			value := float64(tokens) / elapsed.Seconds()
			rate = &value
		}
	}
	if !s.first.IsZero() {
		s.trace.StreamStartup(s.startup)
	}
	s.trace.StreamResult(state, s.last, s.maxGap, s.hasGap, s.gaps, s.heartbeats, rate, disconnected)
}

// Some upstreams deliver a complete output item without any delta events.
func (s *sseDiagnostics) observeItem(item gjson.Result, added bool) {
	switch kind := item.Get("type").String(); kind {
	case "reasoning":
		s.previousKind = "reasoning"
	case "function_call", "custom_tool_call":
		// An added item can be just a placeholder. Completed items remain
		// valid even when a tool takes no arguments and has no deltas.
		if added && ((kind == "function_call" && item.Get("arguments").String() == "") ||
			(kind == "custom_tool_call" && item.Get("input").String() == "")) {
			s.previousKind = "tool"
			return
		}
		if !s.tool {
			s.trace.Mark("first_tool")
			s.tool = true
		}
	case "message", "":
		if s.text {
			return
		}
		item.Get("content").ForEach(func(_, part gjson.Result) bool {
			if part.Get("type").String() == "output_text" && part.Get("text").String() != "" {
				s.trace.Mark("first_text")
				s.text = true
			}
			return !s.text
		})
	}
}
