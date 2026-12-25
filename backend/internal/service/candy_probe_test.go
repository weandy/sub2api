package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/candy"
	"github.com/stretchr/testify/require"
)

type probeGroupRepo struct{ GroupRepository }

func (probeGroupRepo) GetByIDLite(context.Context, int64) (*Group, error) {
	return &Group{ID: 2, Status: StatusActive, Platform: PlatformOpenAI}, nil
}

type probeChannelRepo struct{ ChannelRepository }

func (probeChannelRepo) GetChannelIDByGroupID(context.Context, int64) (int64, error) { return 3, nil }
func (probeChannelRepo) GetByID(context.Context, int64) (*Channel, error) {
	return &Channel{ID: 3, Status: StatusActive, GroupIDs: []int64{2}, ModelMapping: map[string]map[string]string{"openai": {"public": "middle"}}}, nil
}

type probeSettingRepo struct{ SettingRepository }

func (probeSettingRepo) GetValue(context.Context, string) (string, error) {
	return "", ErrSettingNotFound
}

func TestCandyDirectRoutes(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ auth, protocol, path, identity string }{
		{AccountTypeAPIKey, "responses", "/v1/responses", "dedicated"},
		{AccountTypeAPIKey, "responses", "/v1/responses", "account"},
		{AccountTypeAPIKey, "chat", "/v1/chat/completions", "account"},
		{AccountTypeOAuth, "responses", "/backend-api/codex/responses", "account"},
	} {
		t.Run(tc.auth+tc.protocol+tc.identity, func(t *testing.T) {
			expected := "gpt-5"
			if tc.auth == AccountTypeOAuth {
				expected = "gpt-5.4"
			}
			var count atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				var body map[string]any
				if json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Error("invalid body")
					return
				}
				raw, _ := json.Marshal(body)
				if r.URL.Path != tc.path || r.Header.Get("X-Client-Request-Id") != "attempt" || r.Header.Get("Authorization") != "Bearer fixture" ||
					body["model"] != expected || body["stream"] != true || body["store"] != false || body["tools"] != nil || body["previous_response_id"] != nil || !strings.Contains(string(raw), "high") {
					t.Error("incorrect route or payload")
				}
				if (tc.auth == AccountTypeOAuth) != (r.Header.Get("ChatGPT-Account-ID") == "test-account") {
					t.Error("identity mismatch")
				}
				prompt, _ := json.Marshal(candy.ProbePrompt)
				if strings.Count(string(raw), string(prompt)) != 1 {
					t.Error("prompt changed")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Request-ID", "billable")
				if tc.auth == AccountTypeAPIKey {
					w.Header().Set("X-Request-ID", "other")
					w.Header().Set("X-Oneapi-Request-ID", "billable")
				}
				if tc.protocol == "chat" {
					opts, _ := body["stream_options"].(map[string]any)
					if opts["include_usage"] != true {
						t.Error("missing usage option")
					}
					fmt.Fprint(w, "data: "+`{"id":"x","model":"`+expected+`","choices":[{"index":0,"delta":{"content":"21"},"finish_reason":"stop"}]}`+"\n\ndata: "+`{"id":"x","model":"`+expected+`","choices":[],"usage":{"total_tokens":29,"prompt_tokens":25,"completion_tokens":4}}`+"\n\ndata: [DONE]\n\n")
				} else {
					fmt.Fprint(w, "event: response.created\ndata: "+`{"type":"response.created","sequence_number":0,"response":{"id":"x","model":"`+expected+`","status":"in_progress","output":[]}}`+"\n\ndata: "+`{"type":"response.output_text.delta","sequence_number":1,"item_id":"m","output_index":1,"content_index":0,"delta":"21"}`+"\n\ndata: "+`{"type":"response.completed","sequence_number":2,"response":{"id":"x","model":"`+expected+`","status":"completed","usage":{"input_tokens":25,"output_tokens":4},"output":[{"type":"reasoning","summary":"29"},{"id":"m","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"21"}]}]}}`+"\n\n")
				}
			}))
			defer server.Close()
			billing := NewBillingService(nil, nil)
			billing.fallbackPrices[expected] = &ModelPricing{InputPricePerToken: 1e-6, OutputPricePerToken: 2e-6}
			s := &candyResolver{groups: probeGroupRepo{}, channels: probeChannelRepo{}, settings: probeSettingRepo{}, gateway: &OpenAIGatewayService{billingService: billing}, transport: func() *http.Transport {
				tr := candyTransport()
				tr.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
				tr.TLSClientConfig.ServerName = "example.com"
				tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
				}
				return tr
			}}
			a := &Account{ID: 1, Platform: PlatformOpenAI, Type: tc.auth, GroupIDs: []int64{2}, Concurrency: 3, Status: StatusActive, Schedulable: true, UpdatedAt: time.Now(),
				Extra:       map[string]any{"openai_responses_supported": tc.protocol == "responses"},
				Credentials: map[string]any{"api_key": "fixture", "access_token": "fixture", "chatgpt_account_id": "test-account", "chatgpt_user_id": "test-user", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "model_mapping": map[string]any{"middle": "gpt-5"}}}
			cfg := candy.ProbeSettings{Identity: tc.identity, Settings: candy.Defaults(), Group: 2, Protocol: tc.protocol, Model: "public", Timeout: 90, Output: 1024}
			if tc.auth == AccountTypeAPIKey {
				a.Extra[AccountExtraUpstreamRequestIDHeader] = "x-oneapi-request-id"
			}
			if tc.identity == "dedicated" {
				cfg.Binding = "test"
				path := filepath.Join(t.TempDir(), "keys.json")
				t.Setenv("CANDY_PROBE_KEYS_FILE", path)
				r := s.resolve(ctx, a, cfg)
				require.Nil(t, r.Send)
				raw, err := json.Marshal(map[string]candyCredential{"test": {Account: 1, Route: r.Fingerprint, Token: "fixture", Issuer: "a6", Subject: "test"}})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, raw, 0600))
				require.Nil(t, s.resolve(ctx, a, cfg).Send)
				a.Credentials["api_key"] = "other-fixture"
				require.True(t, s.resolve(ctx, a, cfg).CredentialMatches("a6", "test"))
				require.False(t, s.resolve(ctx, a, cfg).CredentialMatches("df", "test"))
			}
			route := s.resolve(ctx, a, cfg)
			require.Empty(t, route.Blocked)
			require.Equal(t, expected, route.Mapped)
			result, upstream := route.Send(ctx, "attempt")
			require.Equal(t, "correct", result.Verdict, result.Reason)
			require.Equal(t, "billable", upstream)
			require.NotNil(t, result.Usage)
			charge, _ := route.Quote.Settle(*result.Usage)
			require.Positive(t, charge)
			require.LessOrEqual(t, charge, route.Quote.Reserve)
			if tc.auth == AccountTypeAPIKey && tc.identity == "account" {
				a.Credentials["api_key"] = "rotated"
				require.NotEqual(t, route.Fingerprint, s.resolve(ctx, a, cfg).Fingerprint)
				a.Credentials["api_key"] = "fixture"
			}
			if tc.auth == AccountTypeOAuth {
				id := int64(44)
				a.ProxyID = &id
				require.Nil(t, s.resolve(ctx, a, cfg).Send)
				a.Proxy = &Proxy{ID: id, Status: StatusActive, Protocol: "socks5", Host: "proxy.example.org", Port: 1080, UpdatedAt: time.Now()}
				proxied := s.resolve(ctx, a, cfg)
				require.NotNil(t, proxied.Send)
				require.NotEqual(t, route.Fingerprint, proxied.Fingerprint)
				a.Proxy, a.ProxyID = nil, nil
			}
			a.UpdatedAt = a.UpdatedAt.Add(time.Minute)
			require.Equal(t, route.Fingerprint, s.resolve(ctx, a, cfg).Fingerprint)
			a.Schedulable = false
			require.Nil(t, s.resolve(ctx, a, cfg).Send)
			a.Schedulable = true
			a.GroupIDs = nil
			require.Nil(t, s.resolve(ctx, a, cfg).Send)
			require.EqualValues(t, 1, count.Load())
		})
	}
}

func TestCandyTransportSingleAttempt(t *testing.T) {
	for code, reason := range map[int]string{302: "redirect", 401: "auth", 429: "rate_limit", 503: "http_error", 200: "interrupted", 0: "interrupted"} {
		var count atomic.Int32
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			count.Add(1)
			if code == 0 {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					conn.Close()
				}
				return
			}
			w.Header().Set("Location", "/retry")
			w.Header().Set("Retry-After", "1200")
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(code)
			fmt.Fprint(w, "data: "+`{"id":"x","model":"m","choices":[{"index":0,"delta":{"content":"21"},"finish_reason":"stop"}]}`+"\n\n")
		}))
		result, _ := sendCandy(context.Background(), server.Client().Transport, server.URL, "fixture", nil, "X-Request-Id", "id", "chat", "m", "high", []byte("{}"))
		server.Close()
		require.EqualValues(t, 1, count.Load())
		require.Equal(t, reason, result.Reason)
		if code == 429 {
			require.Equal(t, 1200, result.RetrySeconds)
		}
	}
}
