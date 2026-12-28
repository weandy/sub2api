//go:build unit

package service

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRelayCompatibilityForwardAndCapture(t *testing.T) {
	body := []byte(`{"model":"gpt-5.2","instructions":"test","stream":false,"prompt_cache_key":"cache-key","prompt_cache_options":{"mode":"explicit","ttl":"24h"},"prompt_cache_breakpoint":true,"input":[{"role":"user","type":"message","prompt_cache_breakpoint":true,"content":[{"type":"input_text","text":"完整正文","prompt_cache_breakpoint":true}]}]}`)
	for _, passthrough := range []bool{false, true} {
		for _, mode := range []string{"implicit", "legacy"} {
			t.Run(fmt.Sprintf("%v-%s", passthrough, mode), func(t *testing.T) {
				cfg := &config.Config{}
				cfg.Gateway.RelayCaptureAccounts = []int64{40}
				cfg.Gateway.RelayCaptureDir = t.TempDir()
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
				c.Request.Header.Set("Authorization", "private-canary")
				c.Request.Header.Set("Cookie", "private-canary")
				SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
				reply := accountBoundHistoryResponse(200, accountBoundHistoryOKBody)
				reply.Header.Set("X-Oneapi-Request-Id", "upstream-123")
				upstream := &httpUpstreamRecorder{resp: reply}
				svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
				acct := &Account{ID: 40, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
					Credentials: map[string]any{"api_key": "private-canary", "base_url": "https://relay.example.test"},
					Extra:       map[string]any{"openai_passthrough": passthrough, "openai_responses_supported": true, "openai_apikey_prompt_cache_mode": mode}}
				done := BeginOpenAIRelayCapture(c, cfg, body)
				result, err := svc.Forward(context.Background(), c, acct, body)
				done()
				require.NoError(t, err)
				require.NotNil(t, result)
				out := upstream.lastBody
				require.NotContains(t, string(out), "prompt_cache_breakpoint")
				require.NotEmpty(t, gjson.GetBytes(out, "prompt_cache_key").String())
				if mode == "implicit" {
					require.Equal(t, "implicit", gjson.GetBytes(out, "prompt_cache_options.mode").String())
					require.Equal(t, "24h", gjson.GetBytes(out, "prompt_cache_options.ttl").String())
				} else {
					require.False(t, gjson.GetBytes(out, "prompt_cache_options").Exists())
				}
				var paths []string
				require.Eventually(t, func() bool {
					paths, _ = filepath.Glob(filepath.Join(cfg.Gateway.RelayCaptureDir, "normal", "*", "*.json.gz"))
					return len(paths) == 1
				}, 2*time.Second, 10*time.Millisecond)
				f, err := os.Open(paths[0])
				require.NoError(t, err)
				defer f.Close()
				z, err := gzip.NewReader(f)
				require.NoError(t, err)
				defer z.Close()
				blob, err := io.ReadAll(z)
				require.NoError(t, err)
				require.NotContains(t, string(blob), "private-canary")
				var capture relayCapture
				require.NoError(t, json.Unmarshal(blob, &capture))
				require.Equal(t, string(body), capture.Inbound)
				require.Len(t, capture.Attempts, 1)
				a := capture.Attempts[0]
				require.Equal(t, string(out), a.Outbound)
				require.Equal(t, accountBoundHistoryOKBody, a.Response)
				require.Equal(t, "upstream-123", a.UpstreamRequestID)
				require.Equal(t, 1, a.Usage.OutputTokens)
				require.Equal(t, 1, a.Usage.InputTokens)
			})
		}
	}
}

func TestRelayCaptureCanceledReadAfterCompletion(t *testing.T) {
	attempt := &relayCaptureAttempt{UpstreamStatus: http.StatusOK}
	reader := &relayCaptureReader{
		ReadCloser: &openAIStreamReadThenErrorCloser{reader: strings.NewReader(""), err: context.Canceled},
		record:     &relayCapture{}, attempt: attempt,
	}
	_, err := io.ReadAll(reader)
	require.ErrorIs(t, err, context.Canceled)
	require.True(t, attempt.failed(), "cancellation before a terminal is still a failure")
	attempt.TerminalEvent = "response.completed"
	require.False(t, attempt.failed())
	require.Equal(t, context.Canceled.Error(), attempt.ReadError)
	attempt.ClientDisconnect = true
	require.True(t, attempt.failed())
	attempt.ClientDisconnect = false
	attempt.Failure = "upstream failure"
	require.True(t, attempt.failed())
}

func TestRelayCaptureScopeAndFailure(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader("raw"))
	cfg := &config.Config{}
	BeginOpenAIRelayCapture(c, cfg, nil)()
	_, enabled := c.Get(relayCaptureKey)
	require.False(t, enabled)
	cfg.Gateway.RelayCaptureAccounts = []int64{40}
	cfg.Gateway.RelayCaptureDir = t.TempDir()
	done := BeginOpenAIRelayCapture(c, cfg, []byte("raw"))
	p := &openAIPurchase{c: c, account: &Account{ID: 41}}
	require.Nil(t, p.captureHTTP(c.Request))
	p.account.ID = 40
	finish := p.captureHTTP(c.Request)
	resp := &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader("failure"))}
	finish(resp, nil)
	_, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	done()
	require.Eventually(t, func() bool {
		paths, _ := filepath.Glob(filepath.Join(cfg.Gateway.RelayCaptureDir, "error", "*", "*.json.gz"))
		return len(paths) == 1
	}, 2*time.Second, 10*time.Millisecond)
}

func TestRelayCompatibilityCompaction(t *testing.T) {
	for _, kind := range []string{"compaction", "compaction_summary", "context_compaction"} {
		body := []byte(fmt.Sprintf(`{"input":[{"type":%q,"encrypted_content":"keep"}]}`, kind))
		ctx := WithOpenAICompactionRequirement(context.Background(), body, false)
		for _, mode := range []string{"supported", "input_only", "unsupported"} {
			a := &Account{Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Extra: map[string]any{"openai_apikey_compaction_mode": mode}}
			require.Equal(t, mode != "unsupported", a.acceptsRequestCompaction(ctx, false))
			require.Equal(t, mode == "supported", a.acceptsRequestCompaction(ctx, true))
			require.Equal(t, mode == "supported", a.acceptsRequestCompaction(WithOpenAICompactionRequirement(ctx, nil, true), false))
			out, err := applyOpenAIAPIKeyCompatibility(a, body, false)
			if mode == "unsupported" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, body, out)
			}
		}
	}
	require.True(t, GatewayResponseIsError([]byte(`{"code":400,"msg":"unsupported","usage":{}}`)))
	require.False(t, GatewayResponseIsError([]byte(`{"code":400,"msg":"ok","output":[]}`)))
}

func TestRelayCompatibilityStreamBoundary(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		relay, output, canceled, canRetry bool
	}{
		{"direct", false, false, false, true}, {"relay", true, false, false, false},
		{"output", false, true, false, false}, {"cancel", false, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
			a := &Account{ID: 40, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			if tc.relay {
				a.Type = AccountTypeAPIKey
				a.Credentials = map[string]any{"base_url": "https://relay.example.test"}
			}
			p := &openAIPurchase{c: c, account: a, state: openAIAccepted, status: 200, stream: true}
			p.meter.outputEvent = tc.output
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			failure := &UpstreamFailoverError{StatusCode: 502, StreamReadErrorCode: OpenAIUpstreamHTTP2StreamErrorCode}
			_, err := new(OpenAIGatewayService).finishOpenAIPurchase(ctx, p, nil, failure)
			require.Error(t, err)
			require.Equal(t, tc.canRetry, p.canReplay())
			if !tc.canRetry {
				require.Equal(t, NextAccountStop, failure.NextAccountAction)
			}
		})
	}
}
