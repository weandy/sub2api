//go:build unit

package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestOpenCodeGoSessionIngress(t *testing.T) {
	for _, path := range goIngressPaths {
		upstream := &goIngressUpstream{respond: func(call int) *http.Response {
			if call == 1 {
				return goIngressResponse(502, `{"error":{"code":"bad_gateway"}}`)
			}
			return goIngressResponse(200, goIngressSuccess)
		}}
		router := goIngressRouter(t, goIngressAccounts(2), upstream, &config.Config{}, nil, goIngressCache())
		for range 2 {
			req := goIngressRequest(path, false)
			req.Header.Del("X-OpenCode-Session")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, 200, rec.Code)
		}
		require.Equal(t, []int64{9201, 9202, 9201}, upstream.hits)
		session := upstream.headers[0].Get("X-OpenCode-Session")
		require.NotEmpty(t, session)
		for _, header := range upstream.headers {
			require.Equal(t, []string{session}, header.Values("X-OpenCode-Session"))
		}
	}
}

func TestOpenCodeGoCapacitySwitchBudget(t *testing.T) {
	pending := pendingOpenCodeRetry{accountID: 1, failure: &service.UpstreamFailoverError{StatusCode: 429}}
	released := 0
	selection := &service.AccountSelectionResult{Account: &service.Account{ID: 2}, Acquired: true, ReleaseFunc: func() { released++ }}
	excluded := map[int64]struct{}{}
	count := 0
	handler := &OpenAIGatewayHandler{gatewayService: &service.OpenAIGatewayService{}}
	require.NotNil(t, handler.checkOpenCodeRetry(&pending, selection, excluded, &count, 0, newOpenAIChannelSwitch(handler.gatewayService, nil, zap.NewNop())))
	require.Equal(t, 1, released)
	require.Contains(t, excluded, int64(1))
	require.Nil(t, pending.failure)
}
