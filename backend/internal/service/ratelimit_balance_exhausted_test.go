//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestHandleUpstreamError_BalanceExhaustedStopsAccount(t *testing.T) {
	const balance = `{"error":{"message":"Insufficient account balance"}}`
	pool := map[string]any{"pool_mode": true}
	for _, tc := range []struct {
		name     string
		platform string
		typ      string
		creds    map[string]any
		status   int
		body     string
		want     bool
	}{
		{"pool relay 403", PlatformOpenAI, AccountTypeAPIKey, pool, 403, balance, true},
		{"pool relay 403 user balance", PlatformOpenAI, AccountTypeAPIKey, pool, 403, `{"error":{"message":"Insufficient user balance. Please top up your user balance."}}`, true},
		{"pool relay 402", PlatformOpenAI, AccountTypeAPIKey, pool, 402, balance, true},
		{"plain api key 403", PlatformOpenAI, AccountTypeAPIKey, nil, 403, balance, true},
		{"custom codes 403", PlatformOpenAI, AccountTypeAPIKey, map[string]any{"pool_mode": true, "custom_error_codes_enabled": true, "custom_error_codes": []any{float64(403)}}, 403, balance, true},
		{"custom codes exclude 403", PlatformOpenAI, AccountTypeAPIKey, map[string]any{"pool_mode": true, "custom_error_codes_enabled": true, "custom_error_codes": []any{float64(500)}}, 403, balance, false},
		{"anthropic pool 403", PlatformAnthropic, AccountTypeAPIKey, pool, 403, balance, true},
		{"429 recovers by itself", PlatformOpenAI, AccountTypeAPIKey, pool, 429, balance, false},
		{"weekly quota resets", PlatformOpenAI, AccountTypeAPIKey, pool, 403, `{"error":{"code":"insufficient_quota","message":"weekly quota exhausted"}}`, false},
		{"ordinary 403", PlatformOpenAI, AccountTypeAPIKey, pool, 403, `{"error":{"message":"model access denied"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &recordingSchedulableRepo{}
			blocker := &runtimeBlockRecorder{}
			svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
			svc.SetAccountRuntimeBlocker(blocker)
			account := &Account{ID: 23, Platform: tc.platform, Type: tc.typ, Credentials: tc.creds, Status: StatusActive, Schedulable: true}
			got := svc.HandleUpstreamError(context.Background(), account, tc.status, http.Header{}, []byte(tc.body))
			require.Equal(t, tc.want, got)
			if !tc.want {
				require.Empty(t, repo.calls)
				require.True(t, account.Schedulable)
				return
			}
			require.Len(t, repo.calls, 1)
			require.False(t, repo.calls[0].schedulable)
			require.Equal(t, []string{"upstream_balance_exhausted"}, blocker.reasons)
		})
	}
}

// 线上故障回归：池模式账号余额不足时每单原地重试 4 次，现在应直接换号。
func TestOpenAIForwardBalanceExhaustedDoesNotRetrySameAccount(t *testing.T) {
	upstream := &openAIResetRetryUpstream{responses: []*http.Response{newJSONResponse(http.StatusForbidden, `{"error":{"message":"Insufficient account balance"}}`)}}
	c, rec, body, svc := newOpenAIResetRetryForward(t, upstream, nil)
	repo := &recordingSchedulableRepo{}
	svc.accountRepo = repo
	svc.rateLimitService = NewRateLimitService(repo, nil, svc.cfg, nil, nil)
	account := &Account{ID: 23, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "k", "base_url": "https://relay.example/v1", "pool_mode": true}}
	_, err := svc.Forward(c.Request.Context(), c, account, body)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.True(t, failover.ShouldRetryNextAccount())
	require.False(t, failover.RetryableOnSameAccount)
	require.Len(t, repo.calls, 1)
	require.Zero(t, rec.Body.Len())
}
