//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestOpsSnapshotProjection(t *testing.T) {
	cfg := &config.Config{}
	s := &OpenAIGatewayService{cfg: cfg}
	a := openAIHealthPoolAccount()
	a.Credentials = map[string]any{"api_key": "actual-credential"}
	body := []byte(`{"error":{"message":"DF failed Bearer hidden-token https://df.invalid?key=secret-value","code":"subscription_route_circuit_blocked","retry_after":60,"param":"actual-credential","input":"hidden-input","output":"hidden-output","arguments":"hidden-args","encrypted_content":"hidden-reasoning"},"metadata":"hidden-meta"}`)
	require.Nil(t, s.opsErrorSnapshot(nil, a, nil, body, true))
	cfg.Gateway.LogUpstreamErrorBody = true
	h := http.Header{}
	h.Set("X-Request-ID", "req_DF-123")
	h.Set("Retry-After", "60")
	h.Set("Set-Cookie", "hidden-cookie")
	h.Set("Server", "hidden-server")
	h.Set("Request-Id", "actual-credential")
	h.Set("X-Ratelimit-Reset-Tokens", "hidden-rate")
	h.Set("X-Ratelimit-Remaining-Tokens", "201")
	snap := s.opsErrorSnapshot(nil, a, opsSnapshotHeaders(a, h), body, true)
	raw, err := json.Marshal(snap)
	require.NoError(t, err)
	for _, secret := range []string{"hidden-", "secret-value", "actual-credential"} {
		require.NotContains(t, string(raw), secret)
	}
	for _, field := range []string{"DF failed", "subscription_route_circuit_blocked", "req_DF-123", "201", "60"} {
		require.Contains(t, string(raw), field)
	}
	for _, bad := range []string{`<html>hidden-body</html>`, `{"error":{"message":"hidden-body"`, `{"output":"hidden-body"}`} {
		got := s.opsErrorSnapshot(nil, a, nil, []byte(bad), true)
		require.True(t, got.Omitted)
		require.Empty(t, got.Body)
	}
	require.True(t, s.opsErrorSnapshot(nil, a, nil, body, false).Truncated)
	for _, echo := range []string{`prompt: hidden-input`, `Cookie: secret=hidden-cookie`, `{"messages":"hidden-prompt"}`, `arguments=hidden-args`, `Invalid value 'hidden-input' for input[0].content`, `AgentAssertion hidden-token refused`} {
		data, _ := json.Marshal(map[string]string{"message": echo})
		require.NotContains(t, string(s.opsErrorSnapshot(nil, a, nil, data, true).Body), "hidden-")
	}
	cfg.Gateway.OpsUpstreamErrorSnapshotMaxBytes = 512
	long := []byte(`{"error":{"message":"` + strings.Repeat("请求", 2000) + `"}}`)
	snap = s.opsErrorSnapshot(nil, a, nil, long, true)
	raw, err = json.Marshal(snap)
	require.NoError(t, err)
	require.True(t, snap.Truncated)
	require.True(t, json.Valid(snap.Body))
	require.LessOrEqual(t, len(raw), 512)
	require.NotContains(t, string(raw), "�")
}

func TestOpsSnapshotNestedAndTerminal(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.LogUpstreamErrorBody = true
	s := &OpenAIGatewayService{cfg: cfg}
	a := openAIHealthPoolAccount()
	c, _ := newOpenAIUpstreamErrorTestContext(t)
	for _, sample := range []string{
		`{"success":false,"data":{"error":{"message":"private-vendor"}}}`,
		`{"data":{"response":{"error":{"message":"private-vendor"}}}}`,
		`{"choices":[{"finish_reason":"stop"},{"finish_reason":"error","error":{"message":"private-vendor"}}]}`,
	} {
		raw := []byte(sample)
		require.True(t, GatewayResponseIsError(raw))
		require.NotContains(t, string(publicOpenAIWSEvent(c, raw, "", "public")), "private-vendor")
		require.Contains(t, string(s.opsErrorSnapshot(c, a, nil, raw, true).Body), "private-vendor")
	}
	require.False(t, GatewayResponseIsError([]byte(`{"choices":[{"message":{"content":"example error"},"finish_reason":"stop"}]}`)))
	attempt := beginOpsOpenAIAttempt(c, a, "public")
	s.captureOpsFrame(c, a, []byte(`{"type":"error","error":{"message":"provisional"}}`), "", "error")
	s.captureOpsFrame(c, a, []byte(`{"response":{"error":{"message":"final failure"}}}`), "", "response.failed")
	require.Contains(t, string(attempt.snapshot.Body), "final failure")
	require.NotContains(t, string(attempt.snapshot.Body), "provisional")
}

func TestOpsSnapshotAPIKeyNativeTail(t *testing.T) {
	stream := "event: error\ndata: {\"type\":\"error\",\"error\":{\"code\":\"provider_error\",\"message\":\"provisional-private\"}}\n\n" +
		"event: response.failed\ndata: {\"response\":{\"error\":{\"message\":\"final-private\"}}}\n\n"
	for _, interval := range []int{0, 3} {
		cfg := &config.Config{}
		cfg.Gateway.LogUpstreamErrorBody = true
		cfg.Gateway.StreamDataIntervalTimeout = interval
		s := &OpenAIGatewayService{cfg: cfg, toolCorrector: NewCodexToolCorrector()}
		a := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		c, rec := newOpenAIUpstreamErrorTestContext(t)
		attempt := beginOpsOpenAIAttempt(c, a, "public")
		resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}
		_, err := s.handleStreamingResponse(context.Background(), resp, c, a, time.Now(), "public", "public")
		require.Error(t, err)
		require.NotNil(t, attempt.snapshot)
		require.Contains(t, string(attempt.snapshot.Body), "final-private")
		require.NotContains(t, string(attempt.snapshot.Body), "provisional-private")
		require.NotContains(t, rec.Body.String(), "private")
		require.NotContains(t, rec.Body.String(), "response.failed")
	}
}

func TestOpsSnapshotSSEFramePriority(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.LogUpstreamErrorBody = true
	s := &OpenAIGatewayService{cfg: cfg}
	a := openAIHealthPoolAccount()
	a.Credentials = map[string]any{"session_key": "  456789  "}
	stream := "event: error\ndata: {\"error\":{\"message\":\"provisional\"}}\n\n" +
		"event: response.failed\ndata: {\"response\":{\"error\":{\"code\":456789,\"message\":\"final failure\"}}}\n\n"
	raw := string(s.opsErrorSnapshot(nil, a, nil, []byte(stream), true).Body)
	require.Contains(t, raw, "final failure")
	require.NotContains(t, raw, "provisional")
	require.NotContains(t, raw, "456789")
	require.Equal(t, "[redacted]", opsSnapshotText(a, "session 456789"))
}

func TestOpsSnapshotMislabeledMultilineFallback(t *testing.T) {
	stream := "event: message\ndata: {\"data\":{\ndata: \"error\":{\"message\":\"private-vendor\"}}}\n\n"
	for _, passthrough := range []bool{false, true} {
		c, recorder := newOpenAIUpstreamErrorTestContext(t)
		a := openAIHealthPoolAccount()
		s := &OpenAIGatewayService{cfg: &config.Config{}}
		resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(stream))}
		var err error
		if passthrough {
			_, err = s.handleNonStreamingResponsePassthrough(c.Request.Context(), resp, c, a, "public", "mapped")
		} else {
			_, err = s.handleNonStreamingResponse(c.Request.Context(), resp, c, a, "public", "mapped")
		}
		require.Error(t, err)
		require.NotContains(t, recorder.Body.String(), "private-vendor")
	}
}

func TestOpsSnapshotSameAccountRetryAndPolicy(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.LogUpstreamErrorBody = true
	s := &OpenAIGatewayService{cfg: cfg}
	a := openAIHealthPoolAccount()
	c, _ := newOpenAIUpstreamErrorTestContext(t)
	p := &openAIPurchase{account: a, c: c, state: openAINotSent}
	req := httptest.NewRequest("POST", "/v1/responses", nil)
	require.NoError(t, s.startOpenAIHTTPPurchase(req, p))
	s.observeOpenAIHTTPPurchase(p, &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: max_output_tokens."}}`))}, nil)
	require.NoError(t, s.startOpenAIHTTPPurchase(req, p))
	entry := &OpsInsertErrorLogInput{}
	mark := &CyberPolicyMark{UpstreamStatus: 400, Body: `{"error":{"code":"cyber_policy","message":"Authorization: Bearer hidden-token"},"input":"hidden-user"}`}
	s.AttachPolicyOpsSnapshot(c, a, mark, entry)
	require.Len(t, entry.UpstreamErrors, 2)
	require.Equal(t, 400, entry.UpstreamErrors[0].UpstreamStatusCode)
	require.NoError(t, SanitizeOpsUpstreamErrorsForQueue(entry))
	raw := *entry.UpstreamErrorsJSON
	for _, key := range []string{"retry_same", "rejected", "unsupported_parameter", "cyber_policy"} {
		require.Contains(t, raw, key)
	}
	require.NotContains(t, raw, "hidden-")
}

func TestOpsSnapshotHistory(t *testing.T) {
	log := OpsErrorLogDetail{
		OpsErrorLog: OpsErrorLog{ID: 1, StatusCode: 502, Phase: "upstream", Message: "DF-private", AccountName: "DF-private",
			Platform: "DF-private", Model: "DF-private", UpstreamModel: "DF-private", UpstreamEndpoint: "https://DF-private.invalid", InboundEndpoint: "/v1/responses"},
		UpstreamErrors: `[{"error_snapshot":{"body":{"message":"DF-private"}}}]`,
		ErrorBody:      `{"error":{"message":"DF-private","code":"subscription_route_circuit_blocked","param":"DF-private"}}`,
	}
	for _, dto := range []any{ToUserErrorRequest(&log.OpsErrorLog), ToUserErrorRequestDetail(&log)} {
		raw, err := json.Marshal(dto)
		require.NoError(t, err)
		for _, marker := range []string{"DF-private", "subscription_route_circuit_blocked", "error_snapshot", "upstream_errors"} {
			require.NotContains(t, string(raw), marker)
		}
	}
}

func TestOpsSnapshotWS(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.LogUpstreamErrorBody = true
	s := &OpenAIGatewayService{cfg: cfg}
	c, _ := newOpenAIUpstreamErrorTestContext(t)
	a := openAIHealthPoolAccount()
	require.True(t, s.recordIsolatedOpenAIUpgrade(c, a, &openAIWSDialError{StatusCode: 503, ResponseBody: []byte(relayCircuit503)}))
	beginOpsOpenAIAttempt(c, a, "public")
	frame := []byte(`{"type":"response.failed","response":{"id":"private-vendor","model":"private-vendor","output":["private-user"],"error":{"message":"private-vendor","code":"provider_error"}}}`)
	s.recordIsolatedOpenAIFrame(c, a, frame, "req_123")
	markOpenAIWSClientVisibleFailure(c, "response.failed", frame)
	err, ok := GetOpsStreamError(c)
	require.True(t, ok)
	entry := &OpsInsertErrorLogInput{UpstreamErrors: err.UpstreamErrors}
	require.NoError(t, sanitizeOpsUpstreamErrors(entry))
	require.NotNil(t, entry.UpstreamErrorsJSON)
	require.Contains(t, *entry.UpstreamErrorsJSON, "subscription_route_circuit_blocked")
	require.Contains(t, *entry.UpstreamErrorsJSON, "private-vendor")
	require.NotContains(t, *entry.UpstreamErrorsJSON, "private-user")
	require.NotContains(t, string(publicOpenAIWSEvent(c, frame, "response.failed", "public")), "private-")
}
