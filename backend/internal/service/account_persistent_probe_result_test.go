//go:build unit

package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPersistentProbeResult(t *testing.T) {
	const model = "gpt-5.6-sol"
	completed := "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"error\":null}}\n\n"
	explicit := `{"error":{"type":"invalid_request_error","code":"unsupported_value","param":"reasoning.effort","value":"disabled"}}`
	anchored := `{"error":{"message":"Unsupported value: 'disabled' is not supported with the 'gpt-5.6-sol' model. Supported values are: 'low'."}}`
	for _, tc := range []struct {
		name                           string
		status                         int
		content, body, verdict, reason string
	}{
		{"completion", 200, "text/event-stream; charset=utf-8", completed, "accepted", "completed"},
		{"empty content type sse", 200, "", completed, "accepted", "completed"},
		{"multiline", 200, "text/event-stream", ": keepalive\r\nevent: response.done\r\ndata: {\"type\":\"response.done\",\r\ndata: \"response\":{\"status\":\"completed\"}}\r\n\r\n", "accepted", "completed"},
		{"trailing space event header", 200, "text/event-stream", "event: response.completed \n" + completed, "accepted", "completed"},
		{"keepalive empty object before completed", 200, "text/event-stream", "event: keepalive\ndata: {}\n\n" + completed, "accepted", "completed"},
		{"numeric code in intermediate frame", 200, "text/event-stream", "data: {\"type\":\"codex.rate_limits\",\"code\":200,\"value\":1}\n\n" + completed, "accepted", "completed"},
		{"concatenated json frames", 200, "text/event-stream", "data: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\"}}{\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"error\":null}}\n\n", "accepted", "completed"},
		{"concatenated json frames with leading event header", 200, "text/event-stream", "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\"}}{\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"error\":null}}\n\n", "accepted", "completed"},
		{"custom non-terminal empty object before completed", 200, "text/event-stream", "event: codex.heartbeat\ndata: {}\n\n" + completed, "accepted", "completed"},
		{"stream numeric error code rejected", 200, "text/event-stream", "event: error\ndata: {\"type\":\"error\",\"code\":400,\"param\":\"reasoning.effort\",\"message\":\"Unsupported value: 'disabled' is not supported with the 'gpt-5.6-sol' model.\"}\n\n", "rejected", "disabled_unsupported"},
		{"flat error event without type", 200, "text/event-stream", "event: error\ndata: {\"param\":\"reasoning.effort\",\"message\":\"Unsupported value: 'disabled' is not supported with the 'gpt-5.6-sol' model.\"}\n\n", "rejected", "disabled_unsupported"},
		{"json error on 200 status", 200, "application/json", anchored, "rejected", "disabled_unsupported"},
		{"json completed on 200 status", 200, "application/json", `{"status":"completed","error":null,"incomplete_details":null}`, "accepted", "completed"},
		{"json unrecognized on 200 status", 200, "application/json", `{"ok":true}`, "inconclusive", "invalid_response"},
		{"empty content type json error on 200 status", 200, "", anchored, "rejected", "disabled_unsupported"},
		{"stream failure", 200, "text/event-stream", "data: " + `{"type":"response.failed","response":{"status":"failed","error":{"message":"'reasoning.effort' does not support 'disabled'."}}}` + "\n\n" + completed, "rejected", "disabled_unsupported"},
		{"invalid event", 200, "text/event-stream", "event: error\n" + completed, "inconclusive", "invalid_response"},
		{"incomplete", 200, "text/event-stream", strings.TrimSuffix(completed, "\n"), "inconclusive", "stream_incomplete"},
		{"done only", 200, "text/event-stream", "data: [DONE]\n\n", "inconclusive", "stream_incomplete"},
		{"output is ignored", 200, "text/event-stream", "data: " + `{"type":"response.output_text.delta","delta":"reasoning.effort disabled not supported"}` + "\n\n" + completed, "accepted", "completed"},
		{"large legal event", 200, "text/event-stream", "data: " + `{"type":"response.output_text.delta","delta":"` + strings.Repeat("a", 70<<10) + `"}` + "\n\n" + completed, "accepted", "completed"},
		{"too large", 200, "text/event-stream", ":" + strings.Repeat("x", 1<<20) + "\n\n" + completed, "inconclusive", "response_too_large"},
		{"html", 200, "text/html", completed, "inconclusive", "invalid_response"},
		{"explicit", 400, "application/json", explicit, "rejected", "disabled_unsupported"},
		{"actual model", 422, "application/json", anchored, "rejected", "disabled_unsupported"},
		{"wrong model", 422, "application/json", strings.ReplaceAll(anchored, model, "other"), "inconclusive", "upstream_http"},
		{"unknown model", 422, "application/json", strings.ReplaceAll(explicit, "unsupported_value", "model_not_found"), "inconclusive", "upstream_http"},
		{"wrong parameter", 400, "application/json", strings.ReplaceAll(explicit, "reasoning.effort", "input"), "inconclusive", "upstream_http"},
		{"wrong value", 400, "application/json", strings.ReplaceAll(explicit, "disabled", "not_disabled"), "inconclusive", "upstream_http"},
		{"supported values", 400, "application/json", `{"error":{"param":"reasoning.effort","message":"Unsupported value: 'other'. Supported values are: 'disabled'."}}`, "inconclusive", "upstream_http"},
		{"auth", 401, "application/json", explicit, "inconclusive", "upstream_http"},
		{"forbidden", 403, "application/json", explicit, "inconclusive", "upstream_http"},
		{"rate", 429, "application/json", explicit, "inconclusive", "upstream_http"},
		{"server", 500, "application/json", explicit, "inconclusive", "upstream_http"},
		{"redirect", 302, "application/json", explicit, "inconclusive", "upstream_http"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verdict, reason := classifyPersistentProbe(model, tc.status, tc.content, strings.NewReader(tc.body))
			require.Equal(t, tc.verdict, verdict)
			require.Equal(t, tc.reason, reason)
		})
	}
}
