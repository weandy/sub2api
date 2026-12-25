package candy

import (
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestCandyProbeConflictingText(t *testing.T) {
	stream := `data: {"type":"response.output_text.delta","sequence_number":0,"response_id":"r","item_id":"i","output_index":0,"content_index":0,"delta":"2"}

data: {"type":"response.output_text.done","sequence_number":1,"response_id":"r","item_id":"i","output_index":0,"content_index":0,"text":"2"}

data: {"type":"response.output_text.delta","sequence_number":2,"response_id":"r","item_id":"i","output_index":0,"content_index":0,"delta":"9"}

data: {"type":"response.completed","sequence_number":3,"response":{"id":"r","model":"m","status":"completed","output":[{"type":"message","role":"assistant","id":"i","status":"completed","content":[{"type":"output_text","text":"29"}]}]}}

`
	for _, s := range []string{stream, strings.ReplaceAll(stream, "9", "1")} {
		result := ParseProbeStream("responses", "m", "high", []byte(s))
		require.Equal(t, "unknown", result.Verdict)
		require.Equal(t, "conflict", result.Reason)
	}
}

func TestCandyProbeResponseRelayFraming(t *testing.T) {
	start := "data: " + `{"type":"response.created","sequence_number":1,"response":{"id":"r","model":"m","status":"in_progress","output":[]}}` + "\n\n"
	end := "data: " + `{"type":"response.completed","sequence_number":2,"response":{"id":"r","model":"m","status":"completed","output":[{"id":"i","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"21"}]}],"usage":{"input_tokens":48,"output_tokens":24}}}` + "\n\n"
	done := "data: [DONE]\n\n"
	plainStart := strings.Replace(start, `"sequence_number":1,`, "", 1)
	plainEnd := strings.Replace(end, `"sequence_number":2,`, "", 1)
	for _, body := range []string{plainEnd, plainStart + plainEnd, start + end, start + end + done, start + strings.Replace(end, "response.completed", "response.done", 1)} {
		got := ParseProbeStream("responses", "m", "high", []byte(body))
		require.Equal(t, "correct", got.Verdict)
		require.NotNil(t, got.Usage)
		require.Equal(t, 24, got.Usage.Output)
	}
	for _, body := range []string{plainStart + end, start + plainEnd, start + done, start + end + done + end, start + end + done + done, start + strings.Replace(end, `"sequence_number":2`, `"sequence_number":3`, 1)} {
		got := ParseProbeStream("responses", "m", "high", []byte(body))
		require.Contains(t, []string{"unknown", "availability"}, got.Verdict)
		require.Nil(t, got.Usage)
	}
}

func TestProbeVisibleOutputAndIndependentUsage(t *testing.T) {
	frame := func(raw string) string { return "data: " + raw + "\r\n\r\n" }
	metadata := ": ping\r\nid: 17\r\n" + frame(`{"type":"codex.rate_limits"}`)
	end := `data: {"type":"response.completed","response":{"id":"r","model":"m","status":"completed","usage":{"input_tokens":48,"output_tokens":7}}}`
	delta := frame(`{"type":"response.output_text.delta","delta":"21"}`)
	textDone := frame(`{"type":"response.output_text.done","text":"21"}`)
	itemDone := frame(`{"type":"response.output_item.done","item":{"type":"message","content":[{"type":"output_text","text":"21"}]}}`)
	for _, body := range []string{metadata + delta + end, textDone + end, itemDone + end, delta + textDone + itemDone + end, strings.Replace(end, `"usage"`, `"output_text":"21","usage"`, 1)} {
		got := ParseProbeStream("responses", "m", "high", []byte(body))
		require.Equal(t, "correct", got.Verdict, got.Reason)
		require.NotNil(t, got.Usage)
	}
	for _, body := range []string{end, delta + strings.Replace(textDone, "21", "29", 1) + end, delta + strings.Replace(end, `"usage"`, `"output_text":"29","usage"`, 1)} {
		got := ParseProbeStream("responses", "m", "high", []byte(body))
		require.Contains(t, []string{"unknown", "availability"}, got.Verdict)
		require.NotNil(t, got.Usage)
	}
	for _, body := range []string{delta, delta + strings.Replace(end, `"m"`, `"wrong"`, 1), delta + strings.Replace(end, `"completed"`, `"incomplete"`, 1)} {
		got := ParseProbeStream("responses", "m", "high", []byte(body))
		require.Contains(t, []string{"unknown", "availability"}, got.Verdict)
		require.Nil(t, got.Usage)
	}
	created := frame(`{"type":"response.created","response":{"id":"r","model":"m"}}`)
	for _, body := range []string{delta + created + end, created + created + delta + end} {
		require.Equal(t, "conflict", ParseProbeStream("responses", "m", "high", []byte(body)).Reason)
	}
	refused := ParseProbeStream("responses", "m", "high", []byte(frame(`{"type":"response.refusal.delta","delta":"no"}`)+end))
	require.Equal(t, "refusal", refused.Reason)
	require.NotNil(t, refused.Usage)
	chat := frame(`{"id":"r","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"29"},"finish_reason":"stop"}]}`) + "data: [DONE]"
	got := ParseProbeStream("chat", "m", "high", []byte(chat))
	require.Equal(t, "wrong", got.Verdict)
	require.Equal(t, "29", got.Answer)
}
