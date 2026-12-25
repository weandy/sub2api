//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestdiag"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// These tests drive the real entry points against scripted upstream answers.
// Cases using a history or context refusal rely on the service's upstream
// classifier, and the second request on its session cooldown and binding.

type upstreamAnswer struct {
	status int
	body   string // empty means a successful answer
}

var (
	answerOK           = upstreamAnswer{status: 200}
	answerForbidden    = upstreamAnswer{403, astraProForbiddenResponse}
	answerHistory      = upstreamAnswer{409, `{"error":{"code":"encrypted_agent_recovery_owner_conflict","message":"private detail"}}`}
	answerContext      = upstreamAnswer{400, `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"private detail"}}`}
	answerContext413   = upstreamAnswer{413, `{"error":{"message":"Your input exceeds the context window of this model. private detail"}}`}
	answerContext502   = upstreamAnswer{502, `{"error":{"message":"Your input exceeds the context window of this model. private detail"}}`}
	contextFailedEvent = `{"type":"response.failed","response":{"id":"resp_x","status":"failed","error":{"code":"context_length_exceeded","message":"private detail"}}}`
	answerContextSSE   = upstreamAnswer{200, "event: response.failed\ndata: " + contextFailedEvent + "\n\n"}
	answerLateContext  = upstreamAnswer{200, "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"partial"}` + "\n\n" +
		"event: response.failed\ndata: " + contextFailedEvent + "\n\n"}
)

const switchTestResponse = `{"id":"resp_ok","object":"response","model":"gpt-5.1","status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"switched-ok"}]}],"usage":{"input_tokens":10,"output_tokens":2,"input_tokens_details":{"cached_tokens":4}}}`

type scriptedUpstream struct {
	service.HTTPUpstream
	headers    http.Header
	models     []string
	answers    []upstreamAnswer
	accountIDs []int64
}

func (u *scriptedUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	u.accountIDs = append(u.accountIDs, accountID)
	u.models = append(u.models, gjson.GetBytes(body, "model").String())
	answer := answerOK
	if len(u.answers) > 0 {
		answer, u.answers = u.answers[0], u.answers[1:]
	}
	contentType := "application/json"
	switch {
	case answer.body == "" && gjson.GetBytes(body, "stream").Bool():
		contentType = "text/event-stream"
		answer.body = "event: response.output_text.delta\n" +
			`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"switched-ok"}` + "\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + switchTestResponse + "}\n\n"
	case answer.body == "":
		answer.body = switchTestResponse
	case strings.HasPrefix(answer.body, "event:"):
		contentType = "text/event-stream"
	}
	headers := http.Header{"Content-Type": []string{contentType}}
	for name, values := range u.headers {
		headers[name] = values
	}
	return &http.Response{
		StatusCode: answer.status, Header: headers,
		Body: io.NopCloser(strings.NewReader(answer.body)),
	}, nil
}

type switchUsageRepo struct {
	service.UsageLogRepository
	models     []string
	tokens     []int
	accountIDs []int64
}

func (r *switchUsageRepo) Create(_ context.Context, log *service.UsageLog) (bool, error) {
	r.accountIDs = append(r.accountIDs, log.AccountID)
	r.models = append(r.models, log.RequestedModel)
	r.tokens = append(r.tokens, log.InputTokens+log.OutputTokens)
	return true, nil
}

type channelSwitchGateway struct {
	*gin.Engine
	cfg      *config.Config
	upstream *scriptedUpstream
	usage    *switchUsageRepo
}

func newChannelSwitchGateway(t *testing.T, answers ...upstreamAnswer) *channelSwitchGateway {
	t.Helper()
	return newConfiguredSwitchGateway(t, false, answers...)
}

func newConfiguredSwitchGateway(t *testing.T, pool bool, answers ...upstreamAnswer) *channelSwitchGateway {
	t.Helper()
	gin.SetMode(gin.TestMode)
	setupOpsErrorLogTestQueue(t, 16)
	accounts := solToolsTestAccounts(true, true, true)
	for i := range accounts {
		accounts[i].Concurrency = 2
		if pool {
			accounts[i].Credentials["pool_mode"] = true
			accounts[i].Credentials["pool_mode_retry_count"] = 3
		}
		accounts[i].Credentials["model_mapping"] = map[string]any{"gpt-5.1": "gpt-5.1", "gpt-5.2": "gpt-5.2"}
		accounts[i].Extra["openai_apikey_responses_websockets_v2_enabled"] = true
		accounts[i].Extra["openai_apikey_responses_websockets_v2_mode"] = service.OpenAIWSIngressModeHTTPBridge
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	repo := &grokCredentialHandlerRepo{accounts: accounts}
	upstream, usage := &scriptedUpstream{answers: answers}, &switchUsageRepo{}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, &goOverflowSticky{bindings: map[string]int64{}}, cfg,
		nil, nil, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(&helperConcurrencyCacheStub{accountSeq: []bool{true, true, true}}), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	h.maxAccountSwitches = 10

	groupID := int64(3132)
	key := &service.APIKey{
		ID: 99, GroupID: &groupID, User: &service.User{ID: 100, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true},
	}
	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router := gin.New()
	router.Use(GatewayClientErrors(OpsErrorLoggerMiddleware(ops)), func(c *gin.Context) {
		if pool && c.Request.Method == http.MethodPost && c.Request.URL.Path == "/v1/responses" {
			body, err := io.ReadAll(c.Request.Body)
			require.NoError(t, err)
			ctx, diag := requestdiag.Begin(c.Request.Context(), "identity", true, 1)
			diag.Decoded(len(body))
			c.Request = c.Request.WithContext(ctx)
			c.Request.Body = httputil.NewPrereadBody(body)
		}
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 100})
	})
	router.POST("/v1/responses", h.Responses)
	router.POST("/v1/chat/completions", h.ChatCompletions)
	router.POST("/v1/messages", h.Messages)
	router.GET("/v1/responses", h.ResponsesWebSocket)
	return &channelSwitchGateway{Engine: router, cfg: cfg, upstream: upstream, usage: usage}
}

var channelSwitchRequests = map[string]struct{ path, body string }{
	"responses":        {"/v1/responses", `{"model":"gpt-5.1","input":"hello","stream":false}`},
	"responses stream": {"/v1/responses", `{"model":"gpt-5.1","input":"hello","stream":true}`},
	"compaction": {"/v1/responses", `{"model":"gpt-5.1","stream":true,"input":[` +
		`{"type":"message","role":"user","content":"hello"},{"type":"compaction_trigger"}]}`},
	"chat":            {"/v1/chat/completions", `{"model":"gpt-5.1","messages":[{"role":"user","content":"hello"}]}`},
	"chat stream":     {"/v1/chat/completions", `{"model":"gpt-5.1","stream":true,"messages":[{"role":"user","content":"hello"}]}`},
	"messages":        {"/v1/messages", `{"model":"gpt-5.1","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`},
	"messages stream": {"/v1/messages", `{"model":"gpt-5.1","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`},
}

func (g *channelSwitchGateway) post(name, session string) *httptest.ResponseRecorder {
	request := channelSwitchRequests[name]
	req := httptest.NewRequest(http.MethodPost, request.path, strings.NewReader(request.body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("session_id", session)
	recorder := httptest.NewRecorder()
	g.ServeHTTP(recorder, req)
	return recorder
}

func drainOpsEntries() (entries []*service.OpsInsertErrorLogInput) {
	for {
		select {
		case job := <-opsErrorLogQueue:
			entries = append(entries, job.entry)
		default:
			return entries
		}
	}
}

func TestOpsSnapshotExhaustion(t *testing.T) {
	for name, upstream := range map[string]upstreamAnswer{
		"bad request": {400, `{"error":{"type":"upstream_error","message":"DF-private"},"input":"hidden-user"}`},
		"unavailable": {503, `{"error":{"code":"subscription_route_circuit_blocked","message":"A6-private","retry_after":30}}`},
		"json error":  {200, `{"error":{"message":"DF-private","code":"invalid_parameter"},"output":["hidden-user"]}`},
		"sse error":   {200, "event: response.failed\ndata: " + contextFailedEvent + "\n\n"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newConfiguredSwitchGateway(t, true, upstream, upstream, upstream)
			g.cfg.Gateway.LogUpstreamErrorBody = true
			g.upstream.headers = http.Header{"X-Request-Id": {"req-private"}, "Server": {"DF-private"}, "Set-Cookie": {"hidden-cookie"}}
			rr := g.post("responses stream", "shared")
			for _, marker := range []string{"private", "hidden-", "subscription_route_circuit_blocked"} {
				require.NotContains(t, rr.Body.String(), marker)
			}
			require.Empty(t, rr.Result().Header.Get("Server"))
			require.Empty(t, rr.Result().Header.Get("Set-Cookie"))
			entries := drainOpsEntries()
			require.NotEmpty(t, entries)
			require.NotNil(t, entries[0].UpstreamErrorsJSON)
			raw := *entries[0].UpstreamErrorsJSON
			require.Contains(t, raw, "error_snapshot")
			require.Contains(t, raw, "private")
			require.NotContains(t, raw, "hidden-")
		})
	}
}

func TestOpsSnapshotSwitch(t *testing.T) {
	weak := upstreamAnswer{400, `{"error":{"type":"upstream_error","message":"Upstream request failed DF-private","arguments":"hidden-user"}}`}
	blocked := upstreamAnswer{503, `{"error":{"message":"A6-private","code":"subscription_route_circuit_blocked","retry_after":60},"input":"hidden-user"}`}
	for name := range channelSwitchRequests {
		t.Run(name, func(t *testing.T) {
			g := newConfiguredSwitchGateway(t, true, weak, blocked, answerOK)
			g.cfg.Gateway.LogUpstreamErrorBody = true
			g.upstream.headers = http.Header{"X-Request-Id": {"req-private"}, "Server": {"DF-private"}, "Set-Cookie": {"hidden-cookie"}}
			rr := g.post(name, "shared")
			require.Equal(t, []int64{1, 2, 3}, g.upstream.accountIDs)
			require.Equal(t, http.StatusOK, rr.Code)
			require.NotContains(t, rr.Body.String(), "private")
			require.NotContains(t, rr.Result().Header.Get("X-Request-Id"), "private")
			require.Empty(t, rr.Result().Header.Get("Server"))
			require.Empty(t, rr.Result().Header.Get("Set-Cookie"))
			entries := drainOpsEntries()
			require.Len(t, entries, 1)
			require.NotNil(t, entries[0].UpstreamErrorsJSON)
			raw := *entries[0].UpstreamErrorsJSON
			require.NotContains(t, raw, "hidden-")
			require.Contains(t, gjson.Get(raw, "0.error_snapshot.body.error.message").String(), "DF-private")
			require.Equal(t, "A6-private", gjson.Get(raw, "1.error_snapshot.body.error.message").String())
			require.Equal(t, "req-private", gjson.Get(raw, "1.error_snapshot.headers.X-Request-Id").String())
		})
	}
}

func TestRelayIsolationSwitchAndAttribution(t *testing.T) {
	weak := upstreamAnswer{400, `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`}
	blocked := upstreamAnswer{503, `{"error":{"code":"subscription_route_circuit_blocked","retry_after":60}}`}
	for name := range channelSwitchRequests {
		t.Run(name, func(t *testing.T) {
			g := newConfiguredSwitchGateway(t, true, weak, blocked, answerOK)
			rr := g.post(name, "shared")
			require.Equal(t, []int64{1, 2, 3}, g.upstream.accountIDs, rr.Body.String())
			require.Equal(t, []int64{3}, g.usage.accountIDs)
			require.Equal(t, http.StatusOK, rr.Code)
			require.Empty(t, rr.Header().Get("Retry-After"))
			entries := drainOpsEntries()
			require.Len(t, entries, 1)
			require.NotNil(t, entries[0].UpstreamErrorsJSON)
			events, err := service.ParseOpsUpstreamErrors(*entries[0].UpstreamErrorsJSON)
			require.NoError(t, err)
			require.Len(t, events, 2)
			for i, e := range events {
				require.NotNil(t, e.Attempt)
				require.Equal(t, i+1, e.Attempt.Number)
				require.Equal(t, 1, e.Attempt.Turn)
				require.Equal(t, "gpt-5.1", e.Attempt.Model)
				require.Equal(t, "rejected", e.Attempt.Execution)
				require.Equal(t, "switch", e.Attempt.Action)
				require.Equal(t, "skipped", e.Attempt.Health)
			}
			require.Equal(t, "relay_unknown_400", events[0].Reason)
			require.Equal(t, "route_circuit_open", events[1].Reason)
			require.Equal(t, int64(60000), events[1].Attempt.RetryAfterMS)
			require.Equal(t, "error.retry_after", events[1].Attempt.RetryAfterSource)
			require.Equal(t, 3, events[1].Attempt.Sends)
			require.Equal(t, int64(3), events[1].Attempt.FinalAccountID)
			require.Equal(t, "success", events[1].Attempt.Outcome)
			if name == "responses" {
				require.Nil(t, events[0].Structure)
				require.Equal(t, "ok", events[1].ShapeStatus)
				require.NotNil(t, events[1].Structure)
				require.Equal(t, 1, events[1].Structure.InputItems)
				require.NotEmpty(t, events[1].Structure.SessionTag)
				require.NotContains(t, *entries[0].UpstreamErrorsJSON, "shared")
			}
			g.post(name, "shared")
			g.post(name, "independent")
			require.Equal(t, []int64{1, 2, 3, 1, 1}, g.upstream.accountIDs)
		})
	}
}

func TestRelayIsolationPairedStream(t *testing.T) {
	bare := `event: error
data: {"type":"error","error":{"code":"subscription_route_circuit_blocked","status":503}}

`
	paid := `event: response.failed
data: {"type":"response.failed","response":{"id":"resp_123","status":"failed","error":{"code":"subscription_route_circuit_blocked","status":503},"usage":{"input_tokens":12,"output_tokens":1}}}

`
	for _, tc := range []struct {
		body   string
		billed int
	}{{bare, 0}, {bare + paid, 1}, {paid, 1}} {
		g := newConfiguredSwitchGateway(t, true, upstreamAnswer{200, tc.body})
		rr := g.post("responses stream", "paired")
		require.Equal(t, []int64{1}, g.upstream.accountIDs, rr.Body.String())
		require.Len(t, g.usage.accountIDs, tc.billed, rr.Body.String())
		require.NotContains(t, rr.Body.String(), "switched-ok")
		entries := drainOpsEntries()
		require.NotEmpty(t, entries)
		require.NotNil(t, entries[0].UpstreamErrorsJSON)
		require.Contains(t, *entries[0].UpstreamErrorsJSON, "route_circuit_open")
	}
}

func TestRelayIsolationRecoveredTurnLimit(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	for turn := 1; turn <= 70; turn++ {
		service.BeginOpsStreamTurn(c, turn)
		c.Set(service.OpsUpstreamErrorsKey, []*service.OpsUpstreamErrorEvent{{AccountID: int64(turn)}})
		keepOpsRecoveredTurn(c)
	}
	kept := c.Value(opsRecoveredTurnsKey).([]*service.OpsUpstreamErrorEvent)
	require.Len(t, kept, 64)
	require.Equal(t, 6, kept[0].DroppedTurnEvents)
	require.Equal(t, int64(7), kept[0].AccountID)
}

func TestRelayIsolationNestedUsage(t *testing.T) {
	for _, body := range []string{
		`{"response":{"error":{"code":"subscription_route_circuit_blocked","usage":{"input_tokens":120,"output_tokens":8}}}}`,
		`{"error":{"code":"subscription_route_circuit_blocked","response":{"usage":{"input_tokens":120,"output_tokens":8}}}}`,
	} {
		g := newConfiguredSwitchGateway(t, true, upstreamAnswer{503, body})
		g.post("responses", "nested")
		require.Equal(t, []int64{1}, g.upstream.accountIDs)
		require.Equal(t, []int64{1}, g.usage.accountIDs)
		require.Equal(t, []int{128}, g.usage.tokens)
	}
}

func TestRelayIsolationSingleUsagePerTurn(t *testing.T) {
	var billing openAIWSTurnBillingAPIKeys
	require.True(t, billing.claimUsage(1))
	require.False(t, billing.claimUsage(1))
	require.True(t, billing.claimUsage(3))
	require.True(t, billing.claimUsage(2))
	require.False(t, billing.claimUsage(2))
	require.False(t, billing.claimUsage(1))
	require.False(t, billing.claimUsage(3))
}

func TestRelayIsolationLaterTurnSelection(t *testing.T) {
	g := newChannelSwitchGateway(t, answerOK, answerContext, answerOK, answerOK)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		g.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", nil)
	require.NoError(t, err)
	defer conn.CloseNow()
	for _, model := range []string{"gpt-5.1", "gpt-5.2", "gpt-5.2"} {
		frame := `{"type":"response.create","model":"` + model + `","input":[{"type":"message","role":"user","content":"hello"}]}`
		require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(frame)))
		for {
			_, event, readErr := conn.Read(ctx)
			require.NoError(t, readErr)
			kind := gjson.GetBytes(event, "type").String()
			require.NotEqual(t, "response.failed", kind, string(event))
			require.NotEqual(t, "error", kind, string(event))
			if kind == "response.completed" {
				break
			}
		}
	}
	_ = conn.Close(coderws.StatusNormalClosure, "done")
	<-done
	require.Equal(t, []int64{1, 1, 2, 2}, g.upstream.accountIDs)
	require.Equal(t, []string{"gpt-5.1", "gpt-5.2", "gpt-5.2", "gpt-5.2"}, g.upstream.models)
	require.Equal(t, []int64{1, 2, 2}, g.usage.accountIDs)
	require.Equal(t, []string{"gpt-5.1", "gpt-5.2", "gpt-5.2"}, g.usage.models)
	entries := drainOpsEntries()
	require.NotEmpty(t, entries)
	require.NotNil(t, entries[0].UpstreamErrorsJSON)
	first := gjson.Get(*entries[0].UpstreamErrorsJSON, "0.attempt")
	require.Equal(t, int64(2), first.Get("turn").Int())
	require.Equal(t, int64(2), first.Get("sends").Int())
}

func TestRelayIsolationExecutionVeto(t *testing.T) {
	for _, answer := range []upstreamAnswer{
		{400, `{"error":{"type":"upstream_error","message":"upstream timed out"}}`},
		{503, `{"message":"upstream request timed out","error":{"code":"subscription_route_circuit_blocked"}}`},
		{400, `{"message":"upstream request timed out","error":{"type":"upstream_error"}}`},
		{503, `{"error":{"code":"subscription_route_circuit_blocked"}`},
		{503, `{"error":{"code":"subscription_route_circuit_blocked","status_code":524}}`},
		{503, `{"error":{"code":"subscription_route_circuit_blocked","response":{"status_code":524}}}`},
		{400, `{"error":{"type":"upstream_error","usage":{"input_tokens":12}}}`},
		{503, `{"error":{"code":"subscription_route_circuit_blocked"},"response":{"id":"resp_accepted"}}`},
	} {
		g := newConfiguredSwitchGateway(t, true, answer)
		g.post("responses", "veto")
		require.Equal(t, []int64{1}, g.upstream.accountIDs, answer.body)
		require.LessOrEqual(t, len(g.usage.accountIDs), 1)
	}
}

func TestOpenAIChannelSwitchRecovers(t *testing.T) {
	for failureName, failure := range map[string]upstreamAnswer{
		"forbidden": answerForbidden,
		// The cases below need the upstream classifier.
		"history": answerHistory, "context 400": answerContext, "context 413": answerContext413,
		"context 502": answerContext502, "context first event": answerContextSSE,
	} {
		for name := range channelSwitchRequests {
			t.Run(failureName+"/"+name, func(t *testing.T) {
				g := newChannelSwitchGateway(t, failure)
				recorder := g.post(name, "session-a")

				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				require.Contains(t, recorder.Body.String(), "switched-ok")
				require.NotContains(t, recorder.Body.String(), "private")
				require.Equal(t, []int64{1, 2}, g.upstream.accountIDs)
				require.Equal(t, []int64{2}, g.usage.accountIDs, "only the answering channel is billed, once")
				entries := drainOpsEntries()
				require.Len(t, entries, 1)
				require.Contains(t, entries[0].ErrorMessage, "Recovered upstream error")
				require.NotEmpty(t, entries[0].UpstreamErrorsJSON)

				require.Equal(t, http.StatusOK, g.post(name, "session-a").Code)
				require.Equal(t, http.StatusOK, g.post(name, "session-b").Code)
				if failureName == "history" {
					require.Equal(t, []int64{1, 2, 2, 1}, g.upstream.accountIDs, "the refusal only concerns its own session")
				}
			})
		}
	}
}

// Needs the upstream classifier.
func TestOpenAIContextExceededTriesOneMoreChannel(t *testing.T) {
	for scenario, answers := range map[string][]upstreamAnswer{
		"400 twice":         {answerContext, answerContext},
		"413 then 502":      {answerContext413, answerContext502},
		"first event twice": {answerContextSSE, answerContextSSE},
		"then forbidden":    {answerContext, answerForbidden},
		"then history":      {answerContext, answerHistory},
	} {
		for name, request := range channelSwitchRequests {
			t.Run(scenario+"/"+name, func(t *testing.T) {
				g := newChannelSwitchGateway(t, answers...)
				recorder := g.post(name, "session-a")

				require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
				require.Equal(t, "context_length_exceeded", gjson.Get(recorder.Body.String(), "error.code").Str)
				require.Equal(t, "invalid_request_error", gjson.Get(recorder.Body.String(), "error.type").Str)
				require.NotContains(t, recorder.Body.String(), "private")
				if request.path == "/v1/messages" {
					require.Contains(t, gjson.Get(recorder.Body.String(), "error.message").Str, "prompt is too long")
				}
				require.Equal(t, []int64{1, 2}, g.upstream.accountIDs)
				require.Empty(t, g.usage.accountIDs)
				entries := drainOpsEntries()
				require.Len(t, entries, 1)
				require.Equal(t, http.StatusBadRequest, entries[0].StatusCode)
			})
		}
	}
}

func TestOpenAIChannelSwitchExhausted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers []upstreamAnswer
		status  int
		code    string
	}{
		{"forbidden", []upstreamAnswer{answerForbidden, answerForbidden, answerForbidden}, http.StatusBadGateway, ""},
		// The cases below need the upstream classifier.
		{"only history", []upstreamAnswer{answerHistory, answerHistory, answerHistory}, http.StatusConflict, "conversation_conflict"},
		{"history last", []upstreamAnswer{answerForbidden, answerHistory, answerHistory}, http.StatusBadGateway, ""},
	} {
		for name := range channelSwitchRequests {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				g := newChannelSwitchGateway(t, tc.answers...)
				recorder := g.post(name, "session-a")

				require.Equal(t, tc.status, recorder.Code, recorder.Body.String())
				require.NotContains(t, recorder.Body.String(), "private")
				if tc.code != "" {
					require.Equal(t, tc.code, gjson.Get(recorder.Body.String(), "error.code").Str)
					require.Equal(t, "false", recorder.Header().Get("X-Should-Retry"))
				} else {
					require.NotContains(t, recorder.Body.String(), "conversation_conflict")
					require.Empty(t, recorder.Header().Get("X-Should-Retry"))
				}
				require.Equal(t, []int64{1, 2, 3}, g.upstream.accountIDs)
				require.Empty(t, g.usage.accountIDs)
				entries := drainOpsEntries()
				require.Len(t, entries, 1)
				require.Equal(t, tc.status, entries[0].StatusCode)
				require.NotEmpty(t, entries[0].UpstreamErrorsJSON)
			})
		}
	}
}

func TestOpenAIContextExceededAfterOutputStaysOnChannel(t *testing.T) {
	g := newChannelSwitchGateway(t, answerLateContext)
	recorder := g.post("responses stream", "session-a")

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, []int64{1}, g.upstream.accountIDs)
	body := recorder.Body.String()
	require.Contains(t, body, "partial")
	require.Equal(t, 1, strings.Count(body, "event: response.failed\n"), body)
	event := body[strings.LastIndex(body, "data: ")+6:]
	require.Equal(t, "context_length_exceeded", gjson.Get(event, "response.error.code").Str)
	require.NotContains(t, body, "private")
	require.Len(t, drainOpsEntries(), 1)
}

var relayConflictingTerminals = `event: error
data: {"type":"error","error":{"code":"subscription_route_circuit_blocked","status":503}}

event: keepalive
data: {"type":"keepalive"}

` + "event: response.failed\ndata: " + contextFailedEvent + "\n\n"

func TestRelayIsolationConflictingTerminals(t *testing.T) {
	for name := range channelSwitchRequests {
		t.Run(name, func(t *testing.T) {
			g := newConfiguredSwitchGateway(t, true, upstreamAnswer{200, relayConflictingTerminals})
			rr := g.post(name, "conflicting")
			require.Equal(t, []int64{1}, g.upstream.accountIDs, rr.Body.String())
			require.Empty(t, g.usage.accountIDs)
			require.NotContains(t, rr.Body.String(), "switched-ok")
		})
	}
}

func TestOpenAIChannelSwitchWebSocket(t *testing.T) {
	for _, tc := range []struct {
		name      string
		answers   []upstreamAnswer
		eventType string
		accounts  []int64
	}{
		{"conflicting terminals", []upstreamAnswer{{200, relayConflictingTerminals}}, "response.failed", []int64{1}},
		{"circuit recovers", []upstreamAnswer{{503, `{"error":{"code":"subscription_route_circuit_blocked","retry_after":30}}`}}, "response.completed", []int64{1, 2}},
		{"forbidden recovers", []upstreamAnswer{answerForbidden}, "response.completed", []int64{1, 2}},
		// The cases below need the upstream classifier.
		{"history recovers", []upstreamAnswer{answerHistory}, "response.completed", []int64{1, 2}},
		{"context recovers", []upstreamAnswer{answerContext}, "response.completed", []int64{1, 2}},
		{"context exhausted", []upstreamAnswer{answerContext, answerContext}, "response.failed", []int64{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newChannelSwitchGateway(t, tc.answers...)
			g.cfg.Gateway.LogUpstreamErrorBody = tc.name == "context exhausted"
			done := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				g.ServeHTTP(w, r)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", nil)
			require.NoError(t, err)
			defer func() { _ = conn.CloseNow() }()
			require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":[{"type":"message","role":"user","content":"hello"}]}`)))

			var event []byte
			for {
				_, event, err = conn.Read(ctx)
				require.NoError(t, err)
				require.NotContains(t, string(event), "private detail")
				if kind := gjson.GetBytes(event, "type").Str; kind == "response.completed" || kind == "response.failed" || kind == "error" {
					break
				}
			}
			require.Equal(t, tc.eventType, gjson.GetBytes(event, "type").Str, string(event))
			if tc.eventType == "response.failed" {
				require.Equal(t, "context_length_exceeded", gjson.GetBytes(event, "response.error.code").Str)
			}
			_ = conn.Close(coderws.StatusNormalClosure, "done")
			<-done
			require.Equal(t, tc.accounts, g.upstream.accountIDs)
			entries := drainOpsEntries()
			require.NotEmpty(t, entries, "a failure or a recovery must leave a record")
			if tc.name == "context exhausted" {
				require.NotNil(t, entries[0].UpstreamErrorsJSON)
				require.Contains(t, *entries[0].UpstreamErrorsJSON, "error_snapshot")
				require.Contains(t, *entries[0].UpstreamErrorsJSON, "private detail")
			}
			if tc.name == "conflicting terminals" {
				for _, entry := range entries {
					require.Equal(t, "upstream_error", entry.ErrorMessage)
					require.NotContains(t, entry.ErrorBody, "private detail")
					for _, field := range []*string{entry.UpstreamErrorMessage, entry.UpstreamErrorDetail, entry.UpstreamErrorsJSON} {
						if field != nil {
							require.NotContains(t, *field, "private detail")
						}
					}
				}
			}
		})
	}
}
