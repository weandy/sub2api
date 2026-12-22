//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	// The only shape in which a genuine context rejection was observed. The data
	// frame carries no type and echoes the request.
	openAIContextFailedSSE = "event: response.failed\n" + `data: {"response":{"id":"resp_failed","instructions":"stay within the context window","error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model. Please adjust your input and try again.","param":"input","type":"invalid_request_error"},"output":[],"status":"failed","usage":null},"sequence_number":2}` + "\n\n"

	openAIContextErrorJSON = `{"error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model. Please adjust your input and try again.","param":"input","type":"invalid_request_error"}}`
	openAIOwnerConflictErr = `{"error":{"code":"encrypted_agent_recovery_owner_conflict","type":"invalid_request_error","message":"Tool history conflict"}}`

	openAICreatedSSE = "event: response.created\n" + `data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[]}}` + "\n\n"
)

func openAIFailedSSE(code, message string) string {
	return "event: response.failed\n" + `data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","output":[],"error":{"code":"` + code + `","message":"` + message + `"}}}` + "\n\n"
}

type openAIRejectionMode struct {
	name, path, body string
	extra            map[string]any
	forward          func(*OpenAIGatewayService, *gin.Context, *Account, []byte) (*OpenAIForwardResult, error)
}

func openAIRejectionModes() []openAIRejectionMode {
	responses := func(s *OpenAIGatewayService, c *gin.Context, a *Account, body []byte) (*OpenAIForwardResult, error) {
		return s.Forward(context.Background(), c, a, body)
	}
	chat := func(s *OpenAIGatewayService, c *gin.Context, a *Account, body []byte) (*OpenAIForwardResult, error) {
		return s.ForwardAsChatCompletions(context.Background(), c, a, body, "", "")
	}
	messages := func(s *OpenAIGatewayService, c *gin.Context, a *Account, body []byte) (*OpenAIForwardResult, error) {
		return s.ForwardAsAnthropic(context.Background(), c, a, body, "", "")
	}
	const input = `"input":[{"type":"message","role":"user","content":"hi"}]}`
	const turns = `"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
	native := map[string]any{"use_responses_api": true}
	passthrough := map[string]any{"use_responses_api": true, "openai_passthrough": true}
	return []openAIRejectionMode{
		{"responses_stream", "/v1/responses", `{"model":"gpt-5.5","stream":true,` + input, native, responses},
		{"responses_json", "/v1/responses", `{"model":"gpt-5.5","stream":false,` + input, native, responses},
		{"passthrough_stream", "/v1/responses", `{"model":"gpt-5.5","stream":true,` + input, passthrough, responses},
		{"passthrough_json", "/v1/responses", `{"model":"gpt-5.5","stream":false,` + input, passthrough, responses},
		{"compact", "/v1/responses/compact", `{"model":"gpt-5.5",` + input, native, responses},
		{"compact_passthrough", "/v1/responses/compact", `{"model":"gpt-5.5",` + input, passthrough, responses},
		{"compact_v2", "/v1/responses", `{"model":"gpt-5.5","stream":true,"input":[{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"}]}`, native, responses},
		{"chat_stream", "/v1/chat/completions", `{"model":"gpt-5.5","stream":true,` + turns, native, chat},
		{"chat_json", "/v1/chat/completions", `{"model":"gpt-5.5",` + turns, native, chat},
		{"messages_stream", "/v1/messages", `{"model":"gpt-5.5","stream":true,` + turns, native, messages},
		{"messages_json", "/v1/messages", `{"model":"gpt-5.5",` + turns, native, messages},
	}
}

func openAIRejectionRelay(extra map[string]any) *Account {
	return &Account{
		ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"api_key": "test", "base_url": "https://relay.example"},
		Extra:       extra,
	}
}

func (m openAIRejectionMode) run(t *testing.T, body string, responses ...*http.Response) (*gin.Context, *httptest.ResponseRecorder, *openAIResetRetryUpstream, *OpenAIForwardResult, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, m.path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	upstream := &openAIResetRetryUpstream{responses: responses}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	result, err := m.forward(svc, c, openAIRejectionRelay(m.extra), []byte(body))
	return c, rec, upstream, result, err
}

func openAIRejectionResponse(status int, body string) *http.Response {
	resp := newOpenAIUpstreamErrorResponse(status, body)
	if bodyHasSSEFraming([]byte(body)) {
		resp.Header.Set("Content-Type", "text/event-stream")
	}
	return resp
}

// Every client protocol must move a proven rejection to another channel
// without charging or writing anything.
func TestOpenAIRejectionMovesToNextChannel(t *testing.T) {
	const merchant = "固定商家当前不可用。 原因：该商家上游返回了错误，平台未能进一步细分原因"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   GatewayFailureReason
	}{
		{"history", 409, openAIOwnerConflictErr, OpenAIHistoryRejectedReason},
		{"context_400", 400, openAIContextErrorJSON, OpenAIContextExceededReason},
		{"context_413", 413, openAIContextErrorJSON, OpenAIContextExceededReason},
		{"context_422", 422, openAIContextErrorJSON, OpenAIContextExceededReason},
		{"context_502", 502, `{"error":{"message":"Your input exceeds the context window of this model.","type":"upstream_error","code":null}}`, OpenAIContextExceededReason},
		{"context_sse", 200, openAIContextFailedSSE, OpenAIContextExceededReason},
		{"context_sse_after_created", 200, ": keepalive\n\n" + openAICreatedSSE + openAIContextFailedSSE, OpenAIContextExceededReason},
		{"context_sse_status_400", 400, openAIContextFailedSSE, OpenAIContextExceededReason},
		{"relay_concurrency", 502, `{"error":{"message":"Concurrency limit exceeded for user, please retry later","type":"upstream_error"}}`, OpenAIChannelUnavailableReason},
		{"relay_unavailable", 502, `{"error":{"message":"Upstream service temporarily unavailable","type":"upstream_error"}}`, OpenAIChannelUnavailableReason},
		{"relay_balance", 403, `{"error":{"message":"Insufficient user balance. Please top up your user balance."}}`, OpenAIChannelUnavailableReason},
		{"relay_merchant", 502, `{"error":{"code":"fixed_merchant_unavailable","message":"` + merchant + `"}}`, OpenAIChannelUnavailableReason},
		{"relay_merchant_sse", 200, openAICreatedSSE + openAIFailedSSE("fixed_merchant_unavailable", merchant), OpenAIChannelUnavailableReason},
		{"relay_all_candidates", 502, `{"error":{"attempt_summary":{"sent":2,"total":2,"upstream_4xx":1,"upstream_5xx":1},"code":"smart_route_all_candidates_failed","message":"智能路由候选均请求失败。 原因：个人池候选均已尝试，没有成功。 解决方案：请稍后重试、切换商家或开启平台兜底。 request_id: r 共记录 2 次候选处理：1 次上游服务错误，1 次上游拒绝请求。","param":"","type":"smart_route_all_candidates_failed"}}`, OpenAIChannelUnavailableReason},
		{"overloaded_sse", 200, openAICreatedSSE + openAIFailedSSE("server_is_overloaded", "Our servers are currently overloaded."), OpenAIChannelUnavailableReason},
	} {
		for _, mode := range openAIRejectionModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				c, rec, upstream, result, err := mode.run(t, mode.body, openAIRejectionResponse(tc.status, tc.body))
				require.Nil(t, result, "a rejected attempt must not be billable")
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Equal(t, tc.want, failover.Reason)
				require.True(t, failover.ShouldRetryNextAccount())
				require.Len(t, upstream.requests, 1)
				require.Empty(t, rec.Body.String())
				require.False(t, IsResponseCommitted(c))
				// The next channel may still succeed: nothing may mark the request.
				require.False(t, IsOpsRequestScopedError(c))
				require.Empty(t, c.Writer.Header().Get("X-Should-Retry"))
				_, marked := c.Get(openAIClientHistoryConflictCode)
				require.False(t, marked)
				if tc.want == OpenAIContextExceededReason {
					require.Equal(t, http.StatusBadRequest, failover.ClientStatusCode)
				}
				if tc.want != OpenAIChannelUnavailableReason {
					require.Equal(t, GatewayFailureScopeRequest, failover.Scope)
					require.False(t, failover.RetryableOnSameAccount)
					require.False(t, failover.ShouldReportAccountScheduleFailure())
				}
			})
		}
	}
}

func TestOpenAIRejectionNeverReplaysUncertainAttempt(t *testing.T) {
	const unavailable = `{"error":{"message":"Service temporarily unavailable","type":"upstream_error"}`
	const delta = `data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"hello"}` + "\n\n"
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"usage", 502, unavailable + `,"usage":{"input_tokens":3,"output_tokens":1}}`},
		{"response_id", 502, unavailable + `,"response":{"id":"resp_1"}}`},
		{"truncated", 502, unavailable},
		{"html", 502, "<html>Service temporarily unavailable</html>"},
		{"empty", 502, ""},
		{"gateway_timeout", 504, unavailable + "}"},
		{"cloudflare_timeout", 524, unavailable + "}"},
		{"relay_timeout", 502, `{"error":{"code":"fixed_merchant_unavailable","message":"固定商家当前不可用。 原因：请求超时"}}`},
		{"unknown_error", 502, `{"error":{"message":"bad gateway","type":"upstream_error"}}`},
		{"echo", 502, `{"error":{"message":"bad gateway"},"request":{"input":"Service temporarily unavailable"}}`},
		{"stream_output", 200, openAICreatedSSE + delta + openAIFailedSSE("server_is_overloaded", "overloaded")},
		{"stream_output_context", 200, openAICreatedSSE + delta + openAIContextFailedSSE},
		{"stream_usage", 200, strings.Replace(openAIFailedSSE("server_is_overloaded", "overloaded"), `"output":[]`, `"output":[],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}`, 1)},
	} {
		for _, mode := range openAIRejectionModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				_, _, upstream, _, err := mode.run(t, mode.body, openAIRejectionResponse(tc.status, tc.body))
				require.Error(t, err)
				require.Len(t, upstream.requests, 1)
				var failover *UpstreamFailoverError
				if errors.As(err, &failover) {
					require.False(t, failover.ShouldRetryNextAccount())
				}
			})
		}
	}
}

func TestOpenAIRejectionKeepsClientErrors(t *testing.T) {
	for _, body := range []string{
		`{"error":{"type":"invalid_request_error","code":"unsupported_parameter","param":"temperature","message":"Unsupported parameter"}}`,
		`{"error":{"type":"invalid_request_error","code":"content_policy_violation","message":"Service temporarily unavailable for this content"}}`,
		`{"error":{"type":"invalid_request_error","code":"string_above_max_length","param":"input[0].content","message":"Invalid 'input[0].content': string too long"}}`,
	} {
		for _, mode := range openAIRejectionModes() {
			t.Run(gjson.Get(body, "error.code").String()+"/"+mode.name, func(t *testing.T) {
				_, _, _, result, err := mode.run(t, mode.body, openAIRejectionResponse(http.StatusBadRequest, body))
				require.Error(t, err)
				require.Nil(t, result)
				var failover *UpstreamFailoverError
				require.False(t, errors.As(err, &failover))
			})
		}
	}
}

// A relay that refuses the credential has not run the request.
func TestOpenAIRelayCredentialRefusalMovesToNextChannel(t *testing.T) {
	for _, mode := range openAIRejectionModes() {
		for _, status := range []int{http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden} {
			t.Run(mode.name+"/"+http.StatusText(status), func(t *testing.T) {
				_, rec, _, result, err := mode.run(t, mode.body, openAIRejectionResponse(status, "<html>denied</html>"))
				require.Nil(t, result)
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.True(t, failover.ShouldRetryNextAccount())
				require.Empty(t, rec.Body.String())
			})
		}
	}
}

func TestOpenAIRejectionReason(t *testing.T) {
	const context, channel = OpenAIContextExceededReason, OpenAIChannelUnavailableReason
	relay := openAIRejectionRelay(nil)
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   GatewayFailureReason
	}{
		{"context sse", 200, openAIContextFailedSSE, context},
		{"context json", 400, openAIContextErrorJSON, context},
		{"context alias", 400, `{"error":{"code":"context_too_large","message":"too large"}}`, context},
		{"context behind generic code", 502, `{"error":{"code":"bad_response_status_code","message":"This model's maximum context length is 8192 tokens."}}`, context},
		{"context plain text", 400, `maximum context length exceeded`, context},
		{"messages wording", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`, context},
		{"body too large", 413, `{"error":{"message":"Request body too large","type":"invalid_request_error"}}`, ""},
		{"string length", 400, `{"error":{"code":"string_above_max_length","param":"input","message":"Input exceeds the context window"}}`, ""},
		{"array length", 400, `{"error":{"code":"array_above_max_length","param":"input","message":"array too long, expected maximum context length"}}`, ""},
		{"output limit", 400, `{"error":{"code":null,"type":"invalid_request_error","param":"max_output_tokens","message":"max_output_tokens is too large for this context window"}}`, ""},
		{"output limit without param", 400, `{"error":{"type":"invalid_request_error","message":"max_tokens is too large: 200000. This model supports at most 128000 completion tokens."}}`, ""},
		{"token rate limit", 429, `{"error":{"type":"tokens","code":"rate_limit_exceeded","message":"Request too large on tokens per min (TPM): Limit 30000, Requested 40000"}}`, ""},
		{"opaque wrapper", 400, `{"error":{"code":"bad_response_status_code","type":"upstream_error","message":"bad response status code 400"}}`, ""},
		{"session metadata", 400, `{"error":{"message":"会话标识、来源或请求类型字段存在冲突"}}`, ""},
		{"echoed instructions", 200, "event: response.failed\n" + `data: {"type":"response.failed","response":{"instructions":"if the context window is exceeded, stop: context_length_exceeded","error":{"code":"server_error","message":"The server had an error"}}}` + "\n\n", ""},
		{"echo before the error", 200, "event: response.created\n" + `data: {"type":"response.created","response":{"instructions":"maximum context length exceeded"}}` + "\n\nevent: response.failed\n" + `data: {"type":"response.failed","response":{"error":{"code":"server_error","message":"The server had an error"}}}` + "\n\n", ""},
		{"specific code wins over wording", 502, `{"error":{"code":"fixed_merchant_unavailable","message":"固定商家当前不可用。 原因：context window exceeded"}}`, channel},
		{"truncated echo", 400, `{"response":{"instructions":"maximum context length exceeded`, ""},

		{"merchant code 502", 502, `{"error":{"code":"fixed_merchant_unavailable","message":"x"}}`, channel},
		{"merchant code 503", 503, `{"error":{"code":"fixed_merchant_unavailable","message":"x"}}`, channel},
		{"merchant code stream", 200, `{"type":"response.failed","response":{"id":"resp_1","error":{"code":"fixed_merchant_unavailable","message":"x"}}}`, channel},
		{"smart route", 503, `{"error":{"code":"smart_route_stream_commit_failure","message":"x"}}`, channel},
		{"smart route usage", 503, `{"error":{"code":"smart_route_stream_commit_failure","message":"x"},"usage":{"input_tokens":9,"output_tokens":1}}`, ""},
		{"smart route all candidates", 502, `{"error":{"attempt_summary":{"sent":2,"total":2,"upstream_4xx":1,"upstream_5xx":1},"code":"smart_route_all_candidates_failed","message":"智能路由候选均请求失败。 原因：个人池候选均已尝试，没有成功。 解决方案：请稍后重试、切换商家或开启平台兜底。 request_id: r 共记录 2 次候选处理：1 次上游服务错误，1 次上游拒绝请求。","param":"","type":"smart_route_all_candidates_failed"}}`, channel},
		{"smart route all candidates usage", 502, `{"error":{"attempt_summary":{"sent":2,"total":2,"upstream_4xx":1,"upstream_5xx":1},"code":"smart_route_all_candidates_failed","message":"智能路由候选均请求失败。 原因：个人池候选均已尝试，没有成功。 解决方案：请稍后重试、切换商家或开启平台兜底。 request_id: r 共记录 2 次候选处理：1 次上游服务错误，1 次上游拒绝请求。","param":"","type":"smart_route_all_candidates_failed"},"usage":{"input_tokens":9,"output_tokens":1}}`, ""},
		{"smart route all candidates timeout", 502, `{"error":{"attempt_summary":{"sent":2,"total":2,"upstream_4xx":1,"upstream_5xx":1},"code":"smart_route_all_candidates_failed","message":"智能路由候选均请求失败。 原因：个人池候选均已尝试，没有成功。 解决方案：请稍后重试、切换商家或开启平台兜底。 request_id: r 共记录 2 次候选处理：1 次上游服务错误，1 次超时。","param":"","type":"smart_route_all_candidates_failed"}}`, ""},
		{"overloaded", 503, `{"error":{"code":"server_is_overloaded","message":"x"}}`, channel},
		{"server error 503", 503, `{"error":{"code":"server_error","message":"x"}}`, channel},
		{"server error 500", 500, `{"error":{"code":"server_error","message":"x"}}`, ""},
		{"server error stream", 200, `{"type":"response.failed","response":{"error":{"code":"server_error","message":"x"}}}`, ""},
		{"no channel", 500, `{"error":{"message":"当前分组无可用渠道"}}`, channel},
		{"timeout status", 524, `{"error":{"code":"fixed_merchant_unavailable","message":"x"}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, openAIRejectionReason(relay, tc.status, []byte(tc.body)))
		})
	}
	// Status 400 wrappers keep their own switchable classification.
	for _, body := range []string{
		`{"error":{"code":"bad_response_status_code","type":"upstream_error","message":"bad response status code 400"}}`,
		`{"error":{"message":"会话标识、来源或请求类型字段存在冲突"}}`,
	} {
		require.True(t, isOpenAIRelayOperational400(http.StatusBadRequest, []byte(body)))
	}
	grok := &Account{Platform: PlatformGrok, Type: AccountTypeAPIKey}
	require.Empty(t, openAIRejectionReason(grok, http.StatusBadRequest, []byte(openAIContextErrorJSON)))
}

func TestOpenAIInputCarriesCompaction(t *testing.T) {
	for body, want := range map[string]bool{
		`{"input":[{"type":"message"},{"type":"compaction","encrypted_content":"x"}]}`: true,
		`{"input":[{"type":"compaction_summary","encrypted_content":"x"}]}`:            true,
		`{"input":{"type":"context_compaction"}}`:                                      true,
		`{"input":[{"type":"\u0063ompaction"}]}`:                                       true,
		`{"input":[{"type":"compaction_trigger"}]}`:                                    false,
		`{"input":[{"type":"message","content":"type compaction"}]}`:                   false,
		`{"input":"compaction"}`:                                                       false,
		`{"metadata":{"type":"compaction"}}`:                                           false,
		``:                                                                             false,
	} {
		require.Equal(t, want, OpenAIInputCarriesCompaction([]byte(body)), body)
	}
}

// Stripping an undecryptable compaction item would silently lose the whole
// conversation, so the request must move on unchanged instead.
func TestOpenAICompactionItemIsNeverDropped(t *testing.T) {
	const rejected = `{"error":{"type":"invalid_request_error","code":"invalid_encrypted_content","message":"The encrypted content could not be verified."}}`
	failedSSE := openAICreatedSSE + openAIFailedSSE("invalid_encrypted_content", "The encrypted content could not be verified.")
	const body = `{"model":"gpt-5.5","stream":true,"input":[{"type":"compaction","encrypted_content":"opaque-history"},{"type":"reasoning","encrypted_content":"opaque-reasoning","summary":[]},{"type":"message","role":"user","content":"hi"}]}`
	for _, mode := range openAIRejectionModes() {
		if mode.name != "responses_stream" && mode.name != "passthrough_stream" {
			continue
		}
		for name, first := range map[string]*http.Response{
			"http":   openAIRejectionResponse(http.StatusBadRequest, rejected),
			"stream": openAIRejectionResponse(http.StatusOK, failedSSE),
		} {
			t.Run(mode.name+"/"+name, func(t *testing.T) {
				_, rec, upstream, result, err := mode.run(t, body, first, openAIRejectionResponse(http.StatusBadRequest, rejected))
				require.Nil(t, result)
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.True(t, failover.IsOpenAIHistoryRejected())
				require.True(t, failover.ShouldRetryNextAccount())
				require.Empty(t, rec.Body.String())
				require.NotEmpty(t, upstream.bodies)
				for _, sent := range upstream.bodies {
					require.Contains(t, string(sent), "opaque-history")
				}
			})
		}
	}
}

func TestOpenAIRejectionClientResponse(t *testing.T) {
	context400 := newOpenAIRequestRejection(OpenAIContextExceededReason, http.StatusBadGateway, nil, []byte(openAIContextErrorJSON))
	c, rec := newOpenAIUpstreamErrorTestContext(t)
	WriteOpenAIUpstreamClientError(c, context400.StatusCode, context400.ResponseBody, "")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "context_length_exceeded", gjson.Get(rec.Body.String(), "error.code").String())
	require.Equal(t, "input", gjson.Get(rec.Body.String(), "error.param").String())

	// Once a keepalive has committed the stream Codex reads response.failed.
	c, rec = newOpenAIUpstreamErrorTestContext(t)
	_, err := io.WriteString(c.Writer, ": keepalive\n\n")
	require.NoError(t, err)
	WriteOpenAIUpstreamClientError(c, context400.StatusCode, context400.ResponseBody, "")
	_, failed, ok := extractOpenAISSETerminalEvent(rec.Body.String())
	require.True(t, ok)
	require.Equal(t, "response.failed", gjson.GetBytes(failed, "type").String())
	require.Equal(t, "context_length_exceeded", gjson.GetBytes(failed, "response.error.code").String())

	event := buildOpenAIContextFailedEvent("gpt-5.5")
	require.Equal(t, "response.failed", gjson.GetBytes(event, "type").String())
	require.Equal(t, "context_length_exceeded", gjson.GetBytes(event, "response.error.code").String())

	c, rec = newOpenAIUpstreamErrorTestContext(t)
	WriteOpenAIUpstreamClientError(c, http.StatusConflict, []byte(openAIOwnerConflictErr), "")
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Equal(t, "false", rec.Header().Get("X-Should-Retry"))
	require.Equal(t, "conversation_conflict", gjson.Get(rec.Body.String(), "error.code").String())
}

func TestPublicGatewayErrorContext(t *testing.T) {
	// A relay name in the message must not hide the code Codex compacts on, and
	// no upstream text may leak.
	body := []byte(`{"error":{"code":"context_length_exceeded","message":"channel secret-relay.example: too long","param":"secret_field"}}`)
	c, _ := newOpenAIUpstreamErrorTestContext(t)
	public := PublicGatewayError(c, http.StatusBadGateway, body)
	require.Equal(t, openAIPublicError{Type: "invalid_request_error", Code: "context_length_exceeded", Message: openAIContextMessage}, public)

	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	require.True(t, strings.HasPrefix(PublicGatewayError(c, http.StatusBadRequest, body).Message, "prompt is too long"))

	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	public = PublicGatewayError(c, http.StatusBadRequest, []byte(`{"error":{"type":"invalid_request_error","message":"Unsupported value","param":"reasoning.effort"}}`))
	require.Equal(t, "reasoning.effort", public.Param)
}
