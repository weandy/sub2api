//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 上游号池无可用账号以 400 返回 "No available accounts" 时是账号级故障，
// 必须换号 failover，不能把 400 透传给下游（下游无法兜底）。
func TestShouldFailoverOn400_NoAvailableAccounts(t *testing.T) {
	svc := &GatewayService{}
	bodies := map[string][]byte{
		"anthropic envelope": []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"No available accounts"}}`),
		"with detail":        []byte(`{"error":{"message":"No available accounts: no available accounts supporting model: claude-opus-5-5"}}`),
		"lowercase":          []byte(`{"error":{"message":"no available accounts"}}`),
		"openai envelope":    []byte(`{"error":{"code":"upstream_error","message":"No available accounts","type":"invalid_request_error"}}`),
		"plain text":         []byte(`No available accounts`),
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			require.True(t, isNoAvailableAccountsBody(body), "should detect %s", name)
			require.True(t, svc.shouldFailoverOn400(body), "should failover for %s", name)
		})
	}
}

func TestNoAvailableAccountsBody_NoFalsePositives(t *testing.T) {
	bodies := map[string][]byte{
		"parameter error": []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 9999999 > 64000"}}`),
		// 请求内容回显里出现该短语不能误触发：结构化 JSON 只看错误信息字段
		"echoed content": []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"messages.0.content: invalid"},"request":{"messages":[{"role":"user","content":"No available accounts"}]}}`),
		"empty":          []byte(``),
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			require.False(t, isNoAvailableAccountsBody(body), "must not detect %s", name)
		})
	}
}

func TestShouldFailoverOpenAIUpstreamResponse_NoAvailableAccounts400(t *testing.T) {
	svc := &OpenAIGatewayService{}
	body := []byte(`{"error":{"message":"No available accounts"}}`)
	require.True(t, svc.shouldFailoverOpenAIUpstreamResponse(&Account{ID: 1, Platform: PlatformOpenAI}, http.StatusBadRequest, "No available accounts", body))
}

func handle400ForTest(t *testing.T, body string) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	svc := newMinimalGatewayService()
	resp := &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(bytes.NewBufferString(body))}
	_, err := svc.handleErrorResponse(context.Background(), resp, c, &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey})
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	return rec.Body.String()
}

func TestHandleErrorResponse400_RedactsInternalStateOnly(t *testing.T) {
	got := handle400ForTest(t, `{"error":{"message":"Post \"http://10.1.2.3:8080/v1/messages\": dial tcp"}}`)
	require.NotContains(t, got, "10.1.2.3")
	require.Contains(t, got, clientFacingUpstreamUnavailableMessage)

	ordinary := `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 300000 tokens"}}`
	require.Equal(t, ordinary, handle400ForTest(t, ordinary))
}

// 透传账号收到同类 400 也要换号，且不能先把错误写给客户端。
func TestAnthropicPassthrough_NoAvailableAccounts400FailsOver(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for body, wantFailover := range map[string]bool{
		`{"error":{"message":"No available accounts"}}`:             true,
		`{"error":{"message":"prompt is too long: 300000 tokens"}}`: false,
	} {
		svc := newAnthropicPassthroughStreamTestService(&tempUnschedScopeRepoStub{}, 0)
		svc.httpUpstream = &anthropicHTTPUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(bytes.NewBufferString(body)),
		}}
		account := &Account{ID: 9, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
			Credentials: map[string]any{"api_key": "k", "base_url": "https://api.anthropic.com"}, Extra: map[string]any{"anthropic_passthrough": true}}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		_, err := svc.forwardAnthropicAPIKeyPassthrough(context.Background(), c, account, []byte(`{"model":"claude-opus-5-5","messages":[]}`), "claude-opus-5-5", "claude-opus-5-5", false, time.Now())
		var failover *UpstreamFailoverError
		require.Equal(t, wantFailover, errors.As(err, &failover), "%s: %v", body, err)
		if wantFailover {
			require.Empty(t, rec.Body.String())
		} else {
			require.Equal(t, body, rec.Body.String())
		}
	}
}
