package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestdiag"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRequestDiagSSE(t *testing.T) {
	const events = ": ping\n\ndata: {\"type\":\"response.in_progress\"}\n\n" +
		"data: {\"type\":\"response.created\"}\n\n" +
		"data: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"function_call\",\"arguments\":\"\"}}\n\n" +
		"event: ping\n: upstream\ndata:\n\ndata:\n\n" +
		"data: {\"type\":\"response.function_call_arguments.delta\",\"delta\":\"{}\"}\n\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
	for _, mode := range []string{"sync", "async", "passthrough"} {
		ctx, trace := requestdiag.Begin(context.Background(), "identity", false, 0)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(ctx, "POST", "/v1/responses", nil)
		svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
		resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(events))}
		account := &Account{ID: 1, Platform: PlatformOpenAI}
		if mode == "async" {
			svc.cfg.Gateway.StreamDataIntervalTimeout = 30
		}
		if mode == "passthrough" {
			_, err := svc.handleStreamingResponsePassthrough(ctx, resp, c, account, time.Now(), "mock", "mock")
			require.NoError(t, err)
		} else {
			_, err := svc.handleStreamingResponse(ctx, resp, c, account, time.Now(), "mock", "mock")
			require.NoError(t, err)
		}
		report, _ := trace.Finish(200, false)
		for _, event := range []string{"first_created", "first_progress", "first_heartbeat", "first_frame", "first_semantic", "first_text", "first_tool", "first_visible_output", "first_content_flush"} {
			require.Contains(t, report.Offsets, event)
		}
		require.Equal(t, "completed", report.Quality.Terminal)
		require.NotNil(t, report.Quality.Startup)
		require.Equal(t, 3, report.Quality.Startup.Heartbeats)
		require.True(t, report.Quality.Startup.Tool)
		require.False(t, report.Quality.Startup.Text)
		require.NotContains(t, rec.Body.String(), "event: ping")
		require.Contains(t, report.Compact(), "first_progress")
		require.Contains(t, rec.Body.String(), "hello")
		require.True(t, rec.Flushed)
	}
}

func TestRequestDiagFilteredHeartbeatGaps(t *testing.T) {
	_, trace := requestdiag.Begin(context.Background(), "identity", false, 0)
	d := sseDiagnostics{trace: trace}
	start := time.Now()
	d.beforeOutput("response.in_progress", start)
	d.filtered(&emptyHeartbeatRun{first: start.Add(3 * time.Second), last: start.Add(7 * time.Second), count: 2, longest: 4 * time.Second})
	d.beforeOutput("response.output_text.delta", start.Add(10*time.Second))
	require.Equal(t, int64(4000), *d.startup.MaxGapMS)
	require.Equal(t, "heartbeat", d.startup.After)
	require.Equal(t, 2, d.startup.Heartbeats)

	d = sseDiagnostics{trace: trace}
	d.observe("response.output_item.added", `{"item":{"type":"custom_tool_call","input":""}}`)
	require.False(t, d.tool)
	d.observe("response.output_item.done", `{"item":{"type":"custom_tool_call","input":""}}`)
	require.True(t, d.tool)
	d = sseDiagnostics{trace: trace}
	d.observe("response.output_text.delta", `{"delta":"hello"}`)
	require.Nil(t, d.startup.MaxGapMS)
}

func TestRequestDiagNoTextForMetadataOrReasoning(t *testing.T) {
	_, trace := requestdiag.Begin(context.Background(), "identity", false, 0)
	observer := sseDiagnostics{trace: trace}
	observer.finishFrame()
	observer.observe("response.created", `{}`)
	require.False(t, observer.frame)
	observer.finishFrame()
	require.True(t, observer.frame)
	require.False(t, observer.semantic)
	observer.observe("response.reasoning_text.delta", `{"delta":"thought"}`)
	observer.observe("response.output_text.delta", `{"delta":""}`)
	require.True(t, observer.semantic)
	require.False(t, observer.text)
	observer.observe("response.completed", `{"response":{"output":[{"content":[{"type":"output_text","text":"ok"}]},{"type":"function_call"}]}}`)
	require.True(t, observer.text)
	require.True(t, observer.tool)
}

func TestRequestDiagLifecycle(t *testing.T) {
	ctx, trace := requestdiag.Begin(context.Background(), "identity", false, 0)
	d := sseDiagnostics{trace: trace}
	d.observe("response.reasoning_text.delta", `{"delta":"a"}`)
	d.flushedOutput()
	before, _ := trace.Finish(200, false)
	require.Contains(t, before.Offsets, "first_reasoning")
	require.NotContains(t, before.Offsets, "first_content_flush")
	d.previous = time.Now().Add(-58 * time.Second)
	d.observe("response.output_text.delta", `{"delta":"x"}`)
	d.wroteContentLine()
	d.flushedOutput()
	d.last = time.Now().Add(-6 * time.Second)
	d.observe("keepalive", "{}")
	d.observe("response.output_text.delta", `{"delta":"y"}`)
	d.observe("response.incomplete", "{}")
	d.finish(ctx, true, 0, nil)
	report, keep := trace.Finish(200, false)
	require.True(t, keep)
	require.Equal(t, "incomplete", report.Quality.Terminal)
	require.Equal(t, "first_content_flush", report.Quality.Disconnect)
	require.Equal(t, 1, report.Quality.Gaps5s)
	require.Equal(t, "reasoning", report.Quality.Startup.After)
	require.GreaterOrEqual(t, *report.Quality.Startup.MaxGapMS, int64(58000))
	require.Zero(t, report.Quality.Startup.Heartbeats)
	require.Equal(t, 1, report.Quality.UpstreamKeepalives)
	require.NotNil(t, report.Quality.MaxGapMS)
	require.GreaterOrEqual(t, *report.Quality.MaxGapMS, int64(6000))
	require.Contains(t, report.Compact(), "first_content_flush")
	require.NotContains(t, report.Compact(), "wait_header")
}

func TestRequestDiagFreezeCancelBeforeDrain(t *testing.T) {
	for _, kind := range []string{"response.cancelled", "response.canceled"} {
		req, cancel := context.WithCancel(context.Background())
		_, trace := requestdiag.Begin(req, "identity", false, 0)
		trace.Mark("forward")
		cancel()
		d := sseDiagnostics{trace: trace}
		d.observe("response.created", "{}")
		d.finishFrame()
		d.observe("response.output_text.delta", `{"delta":"x"}`)
		d.observe(kind, "{}")
		d.finish(context.Background(), false, 0, nil)
		r, keep := trace.Finish(200, true)
		require.True(t, keep)
		require.Equal(t, "forward", r.Quality.Disconnect)
		require.Equal(t, "canceled", r.Quality.Terminal)
		require.Nil(t, r.Quality.MaxGapMS)
	}
}
