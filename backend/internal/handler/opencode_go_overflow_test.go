//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type goOverflowSticky struct {
	service.GatewayCache
	bindings map[string]int64
}

func (cache *goOverflowSticky) GetSessionAccountID(_ context.Context, _ int64, key string) (int64, error) {
	if id := cache.bindings[key]; id != 0 {
		return id, nil
	}
	return 0, service.ErrStickySessionNotFound
}
func (cache *goOverflowSticky) SetSessionAccountID(_ context.Context, _ int64, key string, id int64, _ time.Duration) error {
	cache.bindings[key] = id
	return nil
}
func (cache *goOverflowSticky) RefreshSessionTTL(context.Context, int64, string, time.Duration) error {
	return nil
}
func (cache *goOverflowSticky) DeleteSessionAccountID(_ context.Context, _ int64, key string) error {
	delete(cache.bindings, key)
	return nil
}

type goOverflowConcurrency struct{ *concurrencyCacheMock }

func (cache *goOverflowConcurrency) GetAccountsLoadBatch(_ context.Context, accounts []service.AccountWithConcurrency) (map[int64]*service.AccountLoadInfo, error) {
	loads := map[int64]*service.AccountLoadInfo{}
	for _, account := range accounts {
		loads[account.ID] = &service.AccountLoadInfo{AccountID: account.ID}
	}
	return loads, nil
}

func TestOpenCodeGoOverflowIngress(t *testing.T) {
	for _, path := range goIngressPaths {
		for _, gate := range []bool{false, true} {
			t.Run(path+"/profit="+strconv.FormatBool(gate), func(t *testing.T) {
				cfg := &config.Config{}
				cfg.Gateway.Scheduling.OpenCodeGoStickyOverflow = true
				cfg.Gateway.Scheduling.StickySessionMaxWaiting = 3
				sticky := &goOverflowSticky{bindings: map[string]int64{}}
				upstream := &goIngressUpstream{respond: func(int) *http.Response { return goIngressResponse(200, goIngressSuccess) }}
				cache := &goOverflowConcurrency{goIngressCache()}
				busy := false
				cache.acquireAccountSlotFn = func(_ context.Context, id int64, _ int, _ string) (bool, error) { return id != 9201 || !busy, nil }
				accounts := goIngressAccounts(2)
				rate := .2
				for index := range accounts {
					accounts[index].RateMultiplier = &rate
				}
				router := goIngressRouter(t, accounts, upstream, cfg, sticky, cache)
				for _, full := range []bool{false, true, false} {
					busy = full
					rec := httptest.NewRecorder()
					request := goIngressRequest(path, false)
					if gate {
						ctx := profitSlotTestContext(t, &service.OpenAIGatewayService{}, 9101, false)
						veto, _ := service.OpenAIProfitControlVeto(ctx, &service.Account{})
						require.True(t, veto)
						request = request.WithContext(ctx)
					}
					router.ServeHTTP(rec, request)
					require.Equal(t, 200, rec.Code)
					require.NotEmpty(t, sticky.bindings)
					for _, owner := range sticky.bindings {
						require.EqualValues(t, 9201, owner)
					}
				}
				require.Equal(t, []int64{9201, 9202, 9201}, upstream.hits)
				require.EqualValues(t, 3, cache.releaseAccountCalled)
				for _, header := range upstream.headers {
					require.Equal(t, "test-session", header.Get("X-OpenCode-Session"))
				}
			})
		}
	}
}
