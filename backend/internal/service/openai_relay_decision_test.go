//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

const weakRelay400 = `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`
const relayCircuit503 = `{"error":{"code":"subscription_route_circuit_blocked","retry_after":"60"}}`

func TestRelayIsolationBreakerAndModel(t *testing.T) {
	cfg := &config.Config{}
	encoded, err := json.Marshal(OpenAIAPIKeyHealthBreakerSettings{Enabled: true, WindowMinutes: 2, FailureThreshold: 3, CooldownMinutes: 5})
	require.NoError(t, err)
	cache := &openAIAPIKeyHealthCacheStub{tripped: true}
	repo := &openAIAPIKeyHealthAccountRepo{}
	limiter := NewRateLimitService(repo, nil, cfg, nil, cache)
	limiter.SetSettingService(NewSettingService(&openAIAPIKeyHealthSettingRepo{value: string(encoded)}, cfg))
	limiter.SetOpenAIAPIKeyHealthCache(cache)
	gateway := &OpenAIGatewayService{cfg: cfg, rateLimitService: limiter}
	limiter.SetAccountRuntimeBlocker(gateway)
	account := openAIHealthPoolAccount()
	ctx := context.Background()
	for _, mode := range []string{"default", "custom", "zero", "non_pool"} {
		switch mode {
		case "custom":
			account.Credentials["pool_mode_retry_status_codes"] = []any{float64(503)}
		case "zero":
			account.Credentials["pool_mode_retry_count"] = 0
		case "non_pool":
			account.Credentials["pool_mode"] = false
			account.Credentials["base_url"] = "https://relay.example"
		}
		for status, body := range map[int]string{400: weakRelay400, 503: relayCircuit503} {
			for i := 0; i < 4; i++ {
				raw := []byte(body)
				require.False(t, gateway.handleOpenAIAccountUpstreamError(ctx, account, status, nil, raw, "model-a"))
				failure := gateway.newOpenAIAccountFailoverError(account, status, nil, raw, "", false, true)
				require.True(t, failure.ShouldRetryNextAccount())
				require.False(t, failure.RetryableOnSameAccount)
				require.False(t, failure.ShouldReportAccountScheduleFailure())
				require.False(t, gateway.ReportOpenAIAccountScheduleResult(account, "model-a", false, nil, failure))
				require.False(t, limiter.ObserveOpenAIAPIKeyHealthFailure(ctx, account, &UpstreamFailoverError{StatusCode: status, ResponseBody: raw}))
			}
		}
		require.False(t, gateway.isOpenAIAccountRuntimeBlocked(account))
		require.False(t, gateway.isOpenAIAccountModelRuntimeBlocked(account, "model-a"))
		require.False(t, gateway.isOpenAIAccountModelRuntimeBlocked(account, "model-b"))
		require.Zero(t, cache.recordCalls)
		require.Zero(t, repo.setCalls)
	}
	strong := []byte(`{"error":{"type":"upstream_error","code":"insufficient_user_quota"}}`)
	failure := gateway.newOpenAIAccountFailoverError(account, 400, nil, strong, "", false, false)
	require.Equal(t, OpenAIRelayOperationalReason, failure.Reason)
	require.True(t, failure.ShouldReportAccountScheduleFailure())
	failure.attempt = &OpsOpenAIAttempt{}
	require.True(t, limiter.ObserveOpenAIAPIKeyHealthFailure(ctx, account, failure))
	require.Equal(t, "tripped", failure.attempt.Health)
	require.Equal(t, 1, repo.setCalls)
}

func TestRelayIsolationPreservesExplicitRule(t *testing.T) {
	for status, body := range map[int]string{400: weakRelay400, 503: relayCircuit503} {
		account := openAIModelNotFoundTempAccount()
		account.Credentials["pool_mode"] = true
		account.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
			"error_code": float64(status), "keywords": []any{"upstream_error", "subscription_route_circuit_blocked"}, "duration_minutes": float64(5),
		}}
		repo := &modelNotFoundAccountRepoStub{}
		gateway := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
		require.True(t, gateway.handleOpenAIAccountUpstreamError(context.Background(), account, status, nil, []byte(body), "model-a"))
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "model-a", repo.modelRateLimitCalls[0].scope)
		require.False(t, gateway.isOpenAIAccountRuntimeBlocked(account))
	}
}

func TestRelayIsolationRuleIgnoresEchoes(t *testing.T) {
	account := openAIModelNotFoundTempAccount()
	account.Credentials["pool_mode"] = true
	account.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
		"error_code": float64(503), "keywords": []any{"private-input"}, "duration_minutes": float64(5),
	}}
	repo := &modelNotFoundAccountRepoStub{}
	gateway := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	payload := []byte(`{"type":"response.failed","response":{"output":["private-input"],"error":{"code":"subscription_route_circuit_blocked","details":"private-input"}}}`)
	status, disabled := gateway.handleOpenAIStreamTerminalAccountSideEffects(nil, account, payload, "", nil, "m")
	require.Equal(t, 503, status)
	require.False(t, disabled)
	require.Empty(t, repo.modelRateLimitCalls)
	require.NotContains(t, string(relayRuleBody(payload)), "private-input")
}

func TestRelayIsolationStrictSignalAndDelay(t *testing.T) {
	account := openAIHealthPoolAccount()
	for _, body := range []string{
		`{"error":{"message":"subscription_route_circuit_blocked","retry_after":30}}`,
		`{"error":{"code":"invalid_parameter"},"retry_after":60}`,
		`{"metadata":{"code":"subscription_route_circuit_blocked"}}`,
		`{"error":{"code":"subscription_route_circuit_blocked"}`,
	} {
		require.Empty(t, isolatedRelayReason(account, 503, []byte(body)))
	}
	require.Empty(t, isolatedRelayReason(account, 502, []byte(relayCircuit503)))
	require.Empty(t, isolatedRelayReason(&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, 503, []byte(relayCircuit503)))
	require.Equal(t, OpenAIRelaySessionConflictReason, isolatedRelayReason(account, 400, []byte(`{"error":{"code":"codex_session_identity_conflict"}}`)))
	for _, tt := range []struct {
		body    string
		headers http.Header
		source  string
		delay   time.Duration
	}{
		{relayCircuit503, http.Header{"Retry-After": {"10"}}, "header", 10 * time.Second},
		{relayCircuit503, nil, "error.retry_after", time.Minute},
		{`{"response":{"error":{"retry_after":30}}}`, nil, "response.error.retry_after", 30 * time.Second},
		{`{"retry_after":"0.5"}`, nil, "retry_after", 500 * time.Millisecond},
	} {
		delay, source := relayRetryAfter(tt.headers, []byte(tt.body))
		require.Equal(t, tt.delay, delay)
		require.Equal(t, tt.source, source)
	}
	for _, invalid := range []string{"", "NaN", "Inf", "-1", "0", "1e99", strings.Repeat("9", 65)} {
		delay, source := relayRetryAfter(nil, []byte(`{"retry_after":"`+invalid+`"}`))
		require.Zero(t, delay)
		require.Empty(t, source)
	}
}

type relayReadError struct{}

func (relayReadError) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestRelayIsolationFirstReadWins(t *testing.T) {
	svc := &OpenAIGatewayService{}
	for status, body := range map[int]string{400: weakRelay400, 503: relayCircuit503} {
		for _, extra := range []string{"", `"status":524`, `"usage":{"input_tokens":3}`, `"response":{"output":[{"type":"function_call"}]}`, `"error_details":{},"status_code":503,"status":504`} {
			p := &openAIPurchase{state: openAIUnknown, account: openAIHealthPoolAccount()}
			var reader io.Reader = strings.NewReader(body)
			if extra == "" {
				reader = io.MultiReader(reader, relayReadError{})
			} else {
				reader = strings.NewReader(body[:len(body)-1] + "," + extra + "}")
			}
			resp := &http.Response{StatusCode: status, Body: io.NopCloser(reader)}
			svc.observeOpenAIHTTPPurchase(p, resp, nil)
			raw, _, complete := svc.readOpenAIUpstreamErrorWithCompleteness(resp)
			require.True(t, complete)
			failure := svc.newOpenAIAccountFailoverError(p.account, status, nil, raw, "", false, true)
			_, _ = svc.finishOpenAIPurchase(context.Background(), p, nil, failure)
			require.False(t, p.canReplay(), extra)
			require.False(t, failure.ShouldRetryNextAccount(), extra)
		}
	}
}

func TestRelayIsolationUpgradeIsNotInference(t *testing.T) {
	c, _ := newOpenAIUpstreamErrorTestContext(t)
	account := openAIHealthPoolAccount()
	require.True(t, (&OpenAIGatewayService{}).recordIsolatedOpenAIUpgrade(c, account, &openAIWSDialError{StatusCode: 503, ResponseBody: []byte(relayCircuit503)}))
	require.True(t, IsolatedOpenAIAttempt(c))
	events := c.Value(OpsUpstreamErrorsKey).([]*OpsUpstreamErrorEvent)
	require.Len(t, events, 1)
	require.Nil(t, events[0].Attempt)
	require.Equal(t, "ws_upgrade", events[0].Stage)
	require.Equal(t, "route_circuit_open", events[0].Reason)
	BeginOpsStreamTurn(c, 2)
	require.False(t, IsolatedOpenAIAttempt(c))
}

func TestRelayIsolationEntryPoints(t *testing.T) {
	const pair = `event: error
data: {"type":"error","error":{"code":"subscription_route_circuit_blocked","status":503,"message":"blocked"}}

event: response.failed
data: {"type":"response.failed","response":{"id":"resp_123","status":"failed","error":{"code":"subscription_route_circuit_blocked","status":503,"message":"blocked"},"usage":{"input_tokens":12,"output_tokens":1}}}

`
	withHeartbeat := strings.Replace(pair, "event: response.failed", "event: keepalive\ndata: {\"type\":\"keepalive\"}\n\nevent: response.failed", 1)
	for _, mode := range openAIRejectionModes() {
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{{"weak", 400, weakRelay400}, {"circuit", 503, relayCircuit503}, {"paid", 200, pair}, {"paid_heartbeat", 200, withHeartbeat}, {"masked", 200, relayCircuit503}} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				c, w, u, r, err := mode.run(t, mode.body, openAIRejectionResponse(tc.status, tc.body))
				var f *UpstreamFailoverError
				move := errors.As(err, &f) && f.ShouldRetryNextAccount()
				require.True(t, IsolatedOpenAIAttempt(c), w.Body.String())
				require.Len(t, u.requests, 1)
				require.Equal(t, tc.status != 200, move)
				require.Equal(t, strings.HasPrefix(tc.name, "paid"), r.HasBillableUsage(), w.Body.String())
			})
		}
	}
}

func TestRelayIsolationCompletedAfterError(t *testing.T) {
	const success = `event: error
data: {"type":"error","error":{"code":"subscription_route_circuit_blocked","status":503}}

event: keepalive
data: {"type":"keepalive"}

event: response.completed
data: {"type":"response.completed","response":{"id":"resp_123","model":"gpt-5.5","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"actual result"}]}],"usage":{"input_tokens":120,"output_tokens":8}}}

`
	for _, mode := range openAIRejectionModes() {
		t.Run(mode.name, func(t *testing.T) {
			c, w, upstream, result, err := mode.run(t, mode.body, openAIRejectionResponse(200, success))
			require.NoError(t, err, w.Body.String())
			require.False(t, IsolatedOpenAIAttempt(c))
			require.Len(t, upstream.requests, 1)
			require.NotNil(t, result)
			require.Equal(t, 120, result.Usage.InputTokens)
			require.Equal(t, 8, result.Usage.OutputTokens)
			require.NotContains(t, w.Body.String(), "subscription_route_circuit_blocked")
		})
	}
}

func TestRelayIsolationProvisionalWS(t *testing.T) {
	bare := []byte(`{"type":"error","error":{"code":"subscription_route_circuit_blocked","status":503}}`)
	ping := []byte(`{"type":"ping"}`)
	success := []byte(`{"type":"response.completed","response":{"usage":{"input_tokens":120}}}`)
	failure := []byte(`{"type":"response.failed","response":{"error":{"code":"context_length_exceeded"}}}`)
	account := openAIRejectionRelay(nil)
	for _, tc := range []struct {
		name  string
		next  []byte
		err   error
		want  []byte
		reads int
	}{
		{"eof", nil, io.EOF, bare, 2},
		{"timeout", nil, context.DeadlineExceeded, bare, 2},
		{"heartbeat", ping, nil, bare, relayMaxPendingFrames},
		{"success", success, nil, success, 2},
		{"different_failure", failure, nil, failure, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newOpenAIUpstreamErrorTestContext(t)
			beginOpsOpenAIAttempt(c, account, "test")
			reads := 0
			got := resolveRelayWSError(c, account, bare, func(limit time.Duration) ([]byte, error) {
				require.Positive(t, limit)
				require.LessOrEqual(t, limit, time.Second)
				reads++
				if reads == 1 {
					return ping, nil
				}
				return tc.next, tc.err
			})
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.reads, reads)
			require.Empty(t, openAIStreamRejectionReason(c, account, failure))
			beginOpsOpenAIAttempt(c, account, "next")
			require.False(t, sawProvisionalRelayError(c))
		})
	}
}

func TestRelayIsolationUnresolvedWSEvictsLease(t *testing.T) {
	cfg := newWSFailLoudTestConfig()
	upstream := &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"error","error":{"status":503,"code":"subscription_route_circuit_blocked","usage":{"input_tokens":120}}}`),
		[]byte(`{"type":"response.failed","response":{"id":"resp_late","status":"failed"}}`),
	}}
	pool := newOpenAIWSConnPool(cfg)
	t.Cleanup(pool.Close)
	pool.setClientDialerForTest(&openAIWSQueueDialer{conns: []openAIWSClientConn{upstream}})
	svc := &OpenAIGatewayService{cfg: cfg, cache: &stubGatewayCache{}, openaiWSPool: pool,
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector()}
	account := openAIRejectionRelay(map[string]any{"responses_websockets_v2_enabled": true})
	server, done := startWSIngressTestServer(t, svc, account)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	defer client.CloseNow()
	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"hello"}`)))
	_, frame, err := client.Read(ctx)
	require.NoError(t, err)
	require.Contains(t, string(frame), "error")
	select {
	case err := <-done:
		require.ErrorIs(t, err, errOpenAIPurchaseInterrupted)
	case <-ctx.Done():
		t.Fatal("Unresolved upstream turn remained open")
	}
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	require.True(t, upstream.closed)
	require.Len(t, upstream.writes, 1)
	require.Len(t, upstream.events, 1)
}

func TestRelayIsolationLargeFailurePrivacy(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.LogUpstreamErrorBody = true
	s := &OpenAIGatewayService{cfg: cfg}
	c, _ := newOpenAIUpstreamErrorTestContext(t)
	a := openAIRejectionRelay(nil)
	beginOpsOpenAIAttempt(c, a, "test")
	payload := []byte(`{"type":"response.failed","response":{"output":[{"text":"private-output` + strings.Repeat("x", 5<<20) + `"}],"error":{"code":"subscription_route_circuit_blocked","status":503,"message":"private-message"}}}`)
	s.recordOpenAIStreamUpstreamError(c, a, false, "req", "stream_error", payload, "private-message")
	markOpenAIWSClientVisibleFailure(c, "response.failed", payload)
	streamErr, ok := GetOpsStreamError(c)
	require.True(t, ok)
	require.Equal(t, "route_circuit_open", streamErr.Message)
	require.Equal(t, "route_circuit_open", streamErr.Code)
	require.Empty(t, c.GetString(OpsUpstreamErrorDetailKey))
	require.Equal(t, "route_circuit_open", c.GetString(OpsUpstreamErrorMessageKey))
	entry := &OpsInsertErrorLogInput{UpstreamErrors: c.Value(OpsUpstreamErrorsKey).([]*OpsUpstreamErrorEvent)}
	require.NoError(t, sanitizeOpsUpstreamErrors(entry))
	require.NotNil(t, entry.UpstreamErrorsJSON)
	require.NotContains(t, *entry.UpstreamErrorsJSON, "private-output")
	require.Equal(t, 1, strings.Count(*entry.UpstreamErrorsJSON, "private-message"))
	require.Less(t, len(*entry.UpstreamErrorsJSON), 2048)
}

func TestRelayIsolationAttemptSequence(t *testing.T) {
	c, _ := newOpenAIUpstreamErrorTestContext(t)
	account := openAIHealthPoolAccount()
	BeginOpsStreamTurn(c, 2)
	for n := 1; n <= 5; n++ {
		a := beginOpsOpenAIAttempt(c, account, "model-b")
		require.Equal(t, n, a.Number)
		require.Equal(t, 2, a.Turn)
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{AccountID: account.ID, Platform: account.Platform, UpstreamStatusCode: 503})
	}
	events := c.Value(OpsUpstreamErrorsKey).([]*OpsUpstreamErrorEvent)
	entry := &OpsInsertErrorLogInput{UpstreamErrors: events}
	require.NoError(t, sanitizeOpsUpstreamErrors(entry))
	events[4].Attempt.Model = "later"
	got, err := ParseOpsUpstreamErrors(*entry.UpstreamErrorsJSON)
	require.NoError(t, err)
	require.Equal(t, 5, got[4].Attempt.Number)
	require.Equal(t, "model-b", got[4].Attempt.Model)
	BeginOpsStreamTurn(c, 3)
	require.Equal(t, 1, beginOpsOpenAIAttempt(c, account, "model-c").Number)
}
