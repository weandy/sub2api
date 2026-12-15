//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenCodeGoBoundProxyURL(t *testing.T) {
	id, zero := int64(5), int64(0)
	valid := &Proxy{ID: id, Protocol: "http", Host: "proxy.test", Port: 8080}
	for _, account := range []*Account{nil, {ProxyID: &id}, {ProxyID: &zero, Proxy: &Proxy{}}, {ProxyID: &zero, Proxy: valid}, {ProxyID: &id, Proxy: &Proxy{ID: 6}}} {
		_, err := openCodeGoBoundProxyURL(account)
		require.ErrorIs(t, err, errOpenCodeGoProxyInvalid)
	}
	for _, host := range []string{"", "host ", "bad\nhost", "user@host", "host/name", "host?x", "host#x", "host:8", "[::1]", "bad\\host"} {
		proxy := *valid
		proxy.Host = host
		proxy.Username = "private"
		proxy.Password = "private"
		_, err := openCodeGoBoundProxyURL(&Account{ProxyID: &id, Proxy: &proxy})
		require.ErrorIs(t, err, errOpenCodeGoProxyInvalid)
		require.NotContains(t, err.Error(), "private")
	}
	for _, proxy := range []*Proxy{{ID: id, Host: "host", Protocol: "ftp", Port: 80}, {ID: id, Host: "host", Protocol: "http"}, {ID: id, Host: "host", Protocol: "https", Port: 65536}} {
		_, err := openCodeGoBoundProxyURL(&Account{ProxyID: &id, Proxy: proxy})
		require.ErrorIs(t, err, errOpenCodeGoProxyInvalid)
	}
	url, err := openCodeGoBoundProxyURL(&Account{Proxy: valid})
	require.NoError(t, err)
	require.Empty(t, url)
	url, err = openCodeGoBoundProxyURL(&Account{ProxyID: &id, Proxy: &Proxy{ID: id, Host: "::1", Protocol: "socks5", Port: 1080}})
	require.NoError(t, err)
	require.Equal(t, "socks5h://[::1]:1080", url)
}

func TestOpenCodeGoProxyInference(t *testing.T) {
	for _, route := range []string{"raw", "responses", "chat", "messages", "passthrough", "native"} {
		t.Run(route, func(t *testing.T) {
			for _, valid := range []bool{false, true} {
				account := openCodeGoUsageAccount(7)
				account.Platform = PlatformOpenCodeGo
				id := int64(5)
				account.ProxyID = &id
				if valid {
					account.Proxy = &Proxy{ID: id, Protocol: "http", Host: "proxy.test", Port: 8080}
				}
				upstream := &openCodeGoUsageHTTPStub{body: []byte(`{"id":"resp","output":[],"choices":[],"content":[]}`)}
				pluginMgr := &PluginManager{}
				pluginMgr.route.Store(&pluginRoute{pluginID: 1, rolloutPercent: 100, unavailable: "plugin-must-not-run"})
				svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
				svc.SetPluginManager(pluginMgr)
				model := "gpt-5"
				if route == "raw" {
					model = "deepseek-v4.1-flash"
				}
				if route == "native" {
					model = "qwen3"
				}
				body := `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"max_tokens":20}`
				if route == "responses" || route == "passthrough" {
					body = `{"model":"gpt-5","input":"hi"}`
				}
				ctx := context.Background()
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
				var err error
				switch route {
				case "responses":
					_, err = svc.Forward(ctx, c, account, []byte(body))
				case "messages":
					_, err = svc.ForwardAsAnthropic(ctx, c, account, []byte(body), "", "")
				case "passthrough":
					_, err = svc.forwardOpenAIPassthrough(ctx, c, account, []byte(body), nil, model, false, nil, false, time.Now())
				default:
					_, err = svc.ForwardAsChatCompletions(ctx, c, account, []byte(body), "", "")
				}
				if valid {
					require.EqualValues(t, 1, upstream.calls.Load())
					require.Equal(t, "http://proxy.test:8080", upstream.lastProxy)
				} else {
					require.Zero(t, upstream.calls.Load())
					var failure *UpstreamFailoverError
					require.ErrorAs(t, err, &failure)
					require.Equal(t, 502, failure.StatusCode)
					require.False(t, failure.RetryableOnSameAccount)
				}
			}
		})
	}
}

func TestOpenCodeGoProxyQuota(t *testing.T) {
	account := openCodeGoUsageAccount(7)
	account.Platform = PlatformOpenCodeGo
	id := int64(5)
	account.ProxyID = &id
	repo := &openCodeGoUsageTestRepo{accounts: map[int64]*Account{7: account}}
	upstream := &openCodeGoUsageHTTPStub{}
	quota := NewCNProviderQuotaService(repo, nil, upstream, rawChatCompletionsTestConfig())
	usage := newOpenCodeGoUsageTestService(t, repo, upstream, &upstreamBillingProbeSettingRepo{})
	ctx := context.Background()
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			if _, err := quota.QueryUsageForAccount(ctx, account); err != errOpenCodeGoProxyInvalid {
				t.Error("invalid binding accepted")
			}
		})
	}
	group.Wait()
	require.Nil(t, account.Proxy)
	_, err := usage.refreshLoadedAccount(ctx, account, 1)
	require.ErrorIs(t, err, ErrOpenCodeGoUsageIdentityChanged)
	account.Proxy = &Proxy{ID: id, Protocol: "ftp", Host: "host", Port: 1234}
	snapshot, err := usage.refreshLoadedAccount(ctx, account, 1)
	require.NoError(t, err)
	require.Equal(t, "proxy_binding_invalid", snapshot.LastError)
	require.Equal(t, OpenCodeGoUsageStatusFailed, snapshot.Status)
	require.Zero(t, upstream.calls.Load())
	for _, platform := range []string{PlatformOpenAI, PlatformOpenCodeGo} {
		account.Platform = platform
		account.Credentials["account_mode"] = AccountModeZen
		svc := &OpenAIGatewayService{httpUpstream: upstream}
		resp, err := svc.doOpenAIUpstream(httptest.NewRequest("GET", "/", nil), "original", account)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, "original", upstream.lastProxy)
	}
}
