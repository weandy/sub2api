//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func checkCNQuotaReset(t *testing.T, platform string, rolling, weekly, monthly, want time.Duration) {
	t.Helper()
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	account := &Account{Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModeCoding}, Extra: map[string]any{}}
	for suffix, duration := range map[string]time.Duration{cnExtraSuffix5hReset: rolling, cnExtraSuffixWeeklyReset: weekly, cnExtraSuffixMonthlyReset: monthly} {
		account.Extra[cnExtraKey(platform, suffix)] = now.Add(duration).Format(time.RFC3339)
	}
	got := cnProviderQuotaSnapshotReset(account, now)
	if want == 0 {
		require.Nil(t, got)
		return
	}
	require.NotNil(t, got)
	require.Equal(t, now.Add(want), *got)
}

func TestCNProviderQuotaSnapshotReset_CapsBlindSpotAtTwoHours(t *testing.T) {
	checkCNQuotaReset(t, PlatformZhipu, -time.Hour, 72*time.Hour, 0, 2*time.Hour)
}

func TestCNProviderQuotaSnapshotReset_KeepsResetWithinCap(t *testing.T) {
	checkCNQuotaReset(t, PlatformZhipu, 90*time.Minute, 72*time.Hour, 0, 90*time.Minute)
}

func TestCNProviderQuotaSnapshotReset_KeepsGenuine5hResetBeyondCap(t *testing.T) {
	checkCNQuotaReset(t, PlatformZhipu, 3*time.Hour, 72*time.Hour, 0, 3*time.Hour)
}

func TestCNProviderQuotaSnapshotReset_CapsSelectedWeeklyBeyondCap(t *testing.T) {
	checkCNQuotaReset(t, PlatformZhipu, 4*time.Hour, 3*time.Hour, 0, 2*time.Hour)
}

func TestCNProviderQuotaSnapshotReset_OpenCodeGo(t *testing.T) {
	checkCNQuotaReset(t, PlatformOpenCodeGo, 0, -time.Hour, 72*time.Hour, 2*time.Hour)
	checkCNQuotaReset(t, PlatformOpenCodeGo, 3*time.Hour, 3*time.Hour, 0, 3*time.Hour)
	checkCNQuotaReset(t, PlatformOpenCodeGo, 0, 2*time.Hour, 0, 2*time.Hour)
	checkCNQuotaReset(t, PlatformOpenCodeGo, -time.Hour, -time.Hour, 0, 0)
	now := time.Now()
	require.Nil(t, cnProviderQuotaSnapshotReset(nil, now))
	require.Nil(t, cnProviderQuotaSnapshotReset(&Account{Platform: PlatformOpenCodeGo}, now))
	reset := now.Add(time.Hour).Format(time.RFC3339)
	require.Nil(t, cnProviderQuotaSnapshotReset(&Account{Platform: PlatformZhipu, Credentials: map[string]any{"account_mode": "normal"}, Extra: map[string]any{"zhipu_weekly_reset_at": reset}}, now))
	require.Nil(t, cnProviderQuotaSnapshotReset(&Account{Platform: PlatformCommandCode, Extra: map[string]any{"command_code_weekly_reset_at": reset, "command_code_purchased_credits": 1.0}}, now))
}

func TestOpenCodeGoReactiveSnapshotBlock(t *testing.T) {
	for _, platform := range []string{PlatformOpenCodeGo, PlatformZhipu} {
		repo, blocker := &oauth429RateLimitRepo{}, &runtimeBlockRecorder{}
		limits := &RateLimitService{accountRepo: repo, runtimeBlocker: blocker}
		now := time.Now()
		account := &Account{ID: 1, Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModeCoding}, Extra: map[string]any{cnExtraKey(platform, cnExtraSuffixWeeklyReset): now.Add(72 * time.Hour).Format(time.RFC3339)}}
		if platform == PlatformOpenCodeGo {
			require.True(t, limits.applyCNProviderReactive429(context.Background(), account, nil, nil))
		} else {
			limits.handleCNProviderQuotaExhausted403(context.Background(), account, "")
		}
		require.Equal(t, 1, repo.setRateLimitedCalls)
		require.WithinDuration(t, now.Add(2*time.Hour), repo.lastRateLimitedUntil, time.Second)
		require.Equal(t, []time.Time{repo.lastRateLimitedUntil}, blocker.until)
	}
}
