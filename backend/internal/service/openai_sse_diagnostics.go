package service

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requestdiag"
	"github.com/tidwall/gjson"
)

// Keep the diagnostic milestones independent of the configured billing TTFT.
// A comment or event: line alone is not a completed SSE data frame.
type sseDiagnostics struct {
	trace                                *requestdiag.Trace
	pending, frame, semantic, text, tool bool
}

func (s *sseDiagnostics) finishFrame() {
	if s.pending && !s.frame {
		s.trace.Mark("first_frame")
		s.frame = true
	}
}

func (s *sseDiagnostics) observe(kind, data string) {
	if s.trace == nil || (s.frame && s.text && s.tool) {
		return
	}
	data = strings.TrimSpace(data)
	if data == "" {
		return
	}
	s.pending = true
	if !s.semantic && openAIStreamDataStartsSemanticTTFT(data, kind) {
		s.trace.Mark("first_semantic")
		s.semantic = true
	}
	switch kind {
	case "response.output_item.added", "response.output_item.done":
		s.observeItem(gjson.Get(data, "item"))
	case "response.completed", "response.done":
		gjson.Get(data, "response.output").ForEach(func(_, item gjson.Result) bool {
			s.observeItem(item)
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
}

// Some upstreams deliver a complete output item without any delta events.
func (s *sseDiagnostics) observeItem(item gjson.Result) {
	switch item.Get("type").String() {
	case "function_call", "custom_tool_call":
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
