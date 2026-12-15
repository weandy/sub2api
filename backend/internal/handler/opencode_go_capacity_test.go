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
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

var goIngressPaths = []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"}

type goIngressUpstream struct {
	service.HTTPUpstream
	hits    []int64
	headers []http.Header
	proxies []string
	respond func(int) *http.Response
}

func (upstream *goIngressUpstream) Do(req *http.Request, proxyURL string, id int64, _ int) (*http.Response, error) {
	upstream.hits = append(upstream.hits, id)
	upstream.headers = append(upstream.headers, req.Header.Clone())
	upstream.proxies = append(upstream.proxies, proxyURL)
	return upstream.respond(len(upstream.hits)), nil
}

func goIngressResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

const goIngressSuccess = `{"id":"chatcmpl_test","object":"chat.completion","model":"deepseek-v4.1-flash","choices":[{"index":0,"message":{"role":"assistant","content":"accepted"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`

func goIngressRequest(path string, stream bool) *http.Request {
	body := `{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"first"}],"max_tokens":32`
	if path == "/v1/responses" {
		body = `{"model":"deepseek-v4.1-flash","input":"first"`
	}
	if stream {
		body += `,"stream":true`
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body+"}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-OpenCode-Session", "test-session")
	return req
}

func goIngressAccounts(count int) []service.Account {
	accounts := preContentAccounts(count)
	for index := range accounts {
		accounts[index].Platform = service.PlatformOpenCodeGo
		accounts[index].GroupIDs = []int64{9101}
		accounts[index].Credentials["base_url"] = "https://opencode.ai/zen/go/v1"
	}
	return accounts
}

func goIngressRouter(t *testing.T, accounts []service.Account, upstream service.HTTPUpstream, cfg *config.Config, sticky service.GatewayCache, cache service.ConcurrencyCache) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg.RunMode = config.RunModeSimple
	cfg.Gateway.MaxAccountSwitches = 3
	repo := &grokCredentialHandlerRepo{accounts: accounts}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	concurrency := service.NewConcurrencyService(cache)
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, sticky, cfg, nil, concurrency, service.NewBillingService(cfg, nil), service.NewRateLimitService(repo, nil, cfg, nil, nil), billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	handler := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
	groupID := int64(9101)
	key := &service.APIKey{ID: 9102, GroupID: &groupID, User: &service.User{ID: 9103, Status: service.StatusActive}, Group: &service.Group{ID: groupID, Platform: service.PlatformOpenCodeGo, Status: service.StatusActive, AllowMessagesDispatch: true}}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID, Concurrency: 3})
		c.Next()
	})
	router.POST(goIngressPaths[0], handler.ChatCompletions)
	router.POST(goIngressPaths[1], handler.Responses)
	router.POST(goIngressPaths[2], handler.Messages)
	return router
}

func goIngressCache() *concurrencyCacheMock {
	return &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
}

func TestOpenCodeGoCapacityCancel(t *testing.T) {
	for _, path := range goIngressPaths {
		ctx, cancel := context.WithCancel(context.Background())
		upstream := &goIngressUpstream{respond: func(call int) *http.Response {
			resp := goIngressResponse(429, `{"error":{"code":"overloaded"}}`)
			resp.Header.Set("Retry-After", "30")
			time.AfterFunc(20*time.Millisecond, cancel)
			return resp
		}}
		cache := goIngressCache()
		router := goIngressRouter(t, goIngressAccounts(2), upstream, &config.Config{}, nil, cache)
		router.ServeHTTP(httptest.NewRecorder(), goIngressRequest(path, false).WithContext(ctx))
		cancel()
		require.Equal(t, []int64{9201}, upstream.hits)
		require.EqualValues(t, 1, cache.releaseAccountCalled)
	}
}

func TestOpenCodeGoCapacity(t *testing.T) {
	for _, path := range goIngressPaths {
		for _, test := range []struct {
			name                  string
			count, reject, status int
			want                  []int64
		}{
			{"recover", 2, 1, 200, []int64{9201, 9201}}, {"switch", 2, 4, 200, []int64{9201, 9201, 9201, 9201, 9202}},
			{"zero", 2, 1, 200, []int64{9201, 9202}}, {"long", 2, 1, 200, []int64{9201, 9202}}, {"exhaust", 1, 4, 429, []int64{9201, 9201, 9201, 9201}},
			{"parameter", 2, 1, 400, []int64{9201}}, {"quota", 2, 1, 200, []int64{9201, 9202}},
		} {
			t.Run(path+"/"+test.name, func(t *testing.T) {
				accounts := goIngressAccounts(test.count)
				if test.name == "zero" {
					accounts[0].Credentials["pool_mode"] = true
					accounts[0].Credentials["pool_mode_retry_count"] = 0
				}
				upstream := &goIngressUpstream{respond: func(call int) *http.Response {
					if call > test.reject {
						return goIngressResponse(200, goIngressSuccess)
					}
					resp := goIngressResponse(400, `{"error":{"cause":{"error":{"code":"overloaded"}}}}`)
					switch test.name {
					case "long":
						resp.Header.Set("Retry-After", "31")
					case "recover":
						resp.StatusCode = 429
						resp.Body = io.NopCloser(strings.NewReader(`{"error":{"code":"prefill_cap_refused"}}`))
					case "parameter":
						return goIngressResponse(400, `{"error":{"type":"invalid_request_error","param":"input","message":"invalid"}}`)
					case "quota":
						return goIngressResponse(429, `{"error":{"code":"insufficient_quota","message":"[overloaded]"}}`)
					}
					return resp
				}}
				cache := goIngressCache()
				router := goIngressRouter(t, accounts, upstream, &config.Config{}, nil, cache)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, goIngressRequest(path, false))
				require.Equal(t, test.want, upstream.hits)
				require.EqualValues(t, len(upstream.hits), cache.releaseAccountCalled)
				require.Equal(t, test.status, rec.Code)
				if test.status == 200 {
					require.Contains(t, rec.Body.String(), "accepted")
				}
			})
		}
	}
}

func TestOpenCodeGoProxyInvalidFailoverToValidPeer(t *testing.T) {
	for _, path := range goIngressPaths {
		t.Run(path, func(t *testing.T) {
			accounts := goIngressAccounts(2)
			badProxyID := int64(71)
			goodProxyID := int64(72)
			accounts[0].ProxyID = &badProxyID
			accounts[0].Proxy = nil
			accounts[1].ProxyID = &goodProxyID
			accounts[1].Proxy = &service.Proxy{ID: goodProxyID, Protocol: "http", Host: "proxy.test", Port: 8080}

			upstream := &goIngressUpstream{respond: func(int) *http.Response {
				return goIngressResponse(http.StatusOK, goIngressSuccess)
			}}
			cache := goIngressCache()
			router := goIngressRouter(t, accounts, upstream, &config.Config{}, nil, cache)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, goIngressRequest(path, false))
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, []int64{9202}, upstream.hits, "invalid bound proxy account must make zero upstream calls")
			require.Equal(t, []string{"http://proxy.test:8080"}, upstream.proxies)
			require.Contains(t, rec.Body.String(), "accepted")
		})
	}
}
