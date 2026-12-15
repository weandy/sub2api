//go:build integration

package repository

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type openCodeProjectionHTTP struct {
	service.HTTPUpstream
	calls atomic.Int64
}

func (upstream *openCodeProjectionHTTP) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	upstream.calls.Add(1)
	body := fmt.Sprintf(`{"usage":{"weekly":{"percent":85,"resetsAt":%q}}}`, time.Now().UTC().Add(72*time.Hour).Format(time.RFC3339Nano))
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestOpenCodeGoProjectionIntegrationRunDue(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	redis := testRedis(t)
	cache := NewSchedulerCache(redis)
	repo := newAccountRepositoryWithSQL(tx.Client(), tx, cache)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	settings := service.NewSettingService(NewSettingRepository(tx.Client()), cfg)
	upstream := &openCodeProjectionHTTP{}
	usage := service.NewOpenCodeGoUsageService(repo, upstream, settings)
	t.Cleanup(usage.Stop)
	require.NoError(t, usage.UpdateSettings(ctx, &service.OpenCodeGoUsageSettings{Enabled: true, IntervalMinutes: 15, DebounceMinutes: 1}))
	last := time.Now().Add(-5 * time.Minute)
	create := func(name, platform, key string, refresh bool) *service.Account {
		return mustCreateAccount(t, tx.Client(), &service.Account{Name: name, Platform: platform, Type: service.AccountTypeAPIKey, LastUsedAt: &last,
			Credentials: map[string]any{"api_key": key, "base_url": service.DefaultOpenCodeGoBaseURL, "account_scheduling_threshold": 85},
			Extra:       map[string]any{service.OpenCodeGoUsageAutoRefreshExtraKey: refresh}})
	}
	first := create("first", service.PlatformOpenCodeGo, "shared", true)
	sibling := create("sibling", service.PlatformOpenCodeGo, "shared", true)
	mount := create("mount", service.PlatformOpenAI, "shared", true)
	other := create("other", service.PlatformOpenCodeGo, "independent", false)
	require.NoError(t, usage.RunDue(ctx))
	require.EqualValues(t, 1, upstream.calls.Load())
	for _, account := range []*service.Account{first, sibling, mount, other} {
		loaded, err := repo.GetByID(ctx, account.ID)
		require.NoError(t, err)
		if account != other {
			require.Contains(t, loaded.Extra, service.OpenCodeGoUsageSnapshotExtraKey)
		}
		if account == other || account == mount {
			require.NotContains(t, loaded.Extra, "opencode_go_weekly_used_percent")
			continue
		}
		require.Equal(t, 85.0, loaded.Extra["opencode_go_weekly_used_percent"])
		metadata := buildSchedulerMetadataAccount(*loaded)
		require.NoError(t, cache.SetAccount(ctx, &metadata))
		cached, err := cache.GetAccount(ctx, account.ID)
		require.NoError(t, err)
		decision := service.EvaluateAccountSchedulingThreshold(cached, nil, time.Now())
		require.True(t, decision.ShouldPause)
		require.Greater(t, time.Until(*decision.Until), 2*time.Hour)
	}
	limits := service.NewRateLimitService(repo, nil, cfg, nil, nil)
	limits.SetSettingService(settings)
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, NewGatewayCache(redis), cfg, nil, nil, nil, limits, nil, upstream, nil, nil, nil, nil, nil, nil, settings, nil)
	require.NoError(t, gateway.BindStickySession(ctx, nil, "projection", first.ID))
	selection, _, err := gateway.SelectAccountWithSchedulerForCapability(ctx, nil, "", "projection", "deepseek-v4.1-flash", nil, service.OpenAIUpstreamTransportHTTPSSE, "", false, false, false, service.PlatformOpenCodeGo)
	require.NoError(t, err)
	require.Equal(t, other.ID, selection.Account.ID)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}
