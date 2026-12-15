//go:build unit

package service

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type goProjectionProbeRepo struct {
	AccountRepository
	updates map[string]any
	err     error
}

func (repo *goProjectionProbeRepo) UpdateOpenCodeGoQuotaProjection(_ context.Context, _ *Account, updates map[string]any) error {
	repo.updates = updates
	return repo.err
}

func TestOpenCodeGoProjectionProbe(t *testing.T) {
	account := openCodeGoUsageAccount(3)
	account.Platform = PlatformOpenCodeGo
	upstream := &openCodeGoUsageHTTPStub{body: []byte(`{"rolling":{"percent":0,"resets_at":"2099-01-01T00:00:00Z"},"monthly":{"percent":-1,"resetsAt":"2099-01-01T00:00:00Z"}}`)}
	for _, repo := range []AccountRepository{&goProjectionProbeRepo{}, &goProjectionProbeRepo{err: errors.New("write failed")}, &openCodeGoUsageTestRepo{}} {
		svc := NewCNProviderQuotaService(repo, nil, upstream, rawChatCompletionsTestConfig())
		result, err := svc.QueryUsageForAccount(context.Background(), account)
		require.NoError(t, err)
		require.True(t, result.Success)
		writer, ok := repo.(*goProjectionProbeRepo)
		require.Equal(t, ok && writer.err == nil, result.Persisted)
		if ok {
			require.Len(t, writer.updates, 3)
			require.Equal(t, 0.0, writer.updates["opencode_go_5h_used_percent"])
		}
		if !result.Persisted {
			require.NotEmpty(t, result.Error)
		}
	}
}

func TestOpenCodeGoProjectionWindows(t *testing.T) {
	now := time.Date(2026, 8, 13, 12, 0, 0, 123, time.UTC)
	data, err := parseOpenCodeGoUsageJSON([]byte(`{"usage":{"rolling":{"percent":0,"resets_at":"2026-08-13T15:00:00.123Z"},"weekly":{"percent":0.85,"status":"limited","resetsAt":"2026-08-20T00:00:00Z"},"monthly":{"resetsAt":"2026-09-13T00:00:00Z"}}}`))
	require.NoError(t, err)
	snapshot := &OpenCodeGoUsageSnapshot{Status: OpenCodeGoUsageStatusOK, Data: data, FetchedAt: &now}
	extra := OpenCodeGoSchedulingExtra(snapshot)
	require.Equal(t, map[string]any{"opencode_go_5h_used_percent": 0.0, "opencode_go_5h_reset_at": "2026-08-13T15:00:00.123Z", "opencode_go_weekly_used_percent": 0.85, "opencode_go_weekly_reset_at": "2026-08-20T00:00:00Z", "opencode_go_usage_updated_at": now.Format(time.RFC3339Nano)}, extra)
	for _, invalid := range []float64{-1, 101, math.NaN(), math.Inf(1)} {
		data.Rolling.Percent = invalid
		require.NotContains(t, OpenCodeGoSchedulingExtra(snapshot), "opencode_go_5h_reset_at")
	}
	data.Weekly.ResetsAt = now
	require.Empty(t, OpenCodeGoSchedulingExtra(snapshot))
	data.Weekly.ResetsAt = now.Add(time.Hour)
	data.Weekly.Status = "unknown"
	require.Empty(t, OpenCodeGoSchedulingExtra(snapshot))
	data.Weekly.Status = "ok"
	snapshot.Status = OpenCodeGoUsageStatusFailed
	require.Empty(t, OpenCodeGoSchedulingExtra(snapshot))
	aliasData, err := parseOpenCodeGoUsageJSON([]byte(`{"rolling":{"percent":12,"resetsAt":"   ","resets_at":"2026-08-13T16:00:00Z"}}`))
	require.NoError(t, err)
	require.Equal(t, time.Date(2026, 8, 13, 16, 0, 0, 0, time.UTC), aliasData.Rolling.ResetsAt)
}

func TestOpenCodeGoProjectionPartialAndFailure(t *testing.T) {
	account := openCodeGoUsageAccount(1)
	account.Platform = PlatformOpenCodeGo
	repo := &openCodeGoUsageTestRepo{accounts: map[int64]*Account{1: account}}
	upstream := &openCodeGoUsageHTTPStub{body: []byte(openCodeGoUsageFixture)}
	svc := newOpenCodeGoUsageTestService(t, repo, upstream, nil)
	now := time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	refresh := func() *OpenCodeGoUsageSnapshot {
		snapshot, err := svc.refreshLoadedAccount(context.Background(), account, 15)
		require.NoError(t, err)
		return snapshot
	}
	require.Len(t, OpenCodeGoSchedulingExtra(refresh()), 7)
	now = now.Add(time.Minute)
	upstream.body = []byte(`{"weekly":{"percent":0,"resetsAt":"2026-08-19T00:00:00Z"},"monthly":{"percent":null,"resetsAt":"2026-09-19T00:00:00Z"}}`)
	partial := refresh()
	require.Equal(t, 6.0, partial.Data.Rolling.Percent)
	require.Equal(t, 1.0, partial.Data.Monthly.Percent)
	require.Zero(t, partial.Data.Weekly.Percent)
	projected := OpenCodeGoSchedulingExtra(partial)
	require.Len(t, projected, 3)
	delete(projected, "opencode_go_weekly_reset_at")
	require.Len(t, OpenCodeGoSchedulingExtra(partial), 3)
	now = now.Add(time.Minute)
	upstream.body = []byte(`{"rolling":{"percent":-2,"resetsAt":"2026-08-15T00:00:00Z"}}`)
	failed := refresh()
	require.Equal(t, "invalid_usage_windows", failed.LastError)
	require.Equal(t, partial.FetchedAt, failed.FetchedAt)
	require.Equal(t, partial.Data, failed.Data)
	require.Empty(t, OpenCodeGoSchedulingExtra(failed))
	require.Equal(t, 6.0, account.Extra["opencode_go_5h_used_percent"])
	require.Equal(t, 0.0, account.Extra["opencode_go_weekly_used_percent"])
}

func TestOpenCodeGoProjectionThreshold(t *testing.T) {
	now := time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC)
	account := &Account{Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey, Credentials: map[string]any{}, Extra: map[string]any{"opencode_go_weekly_reset_at": now.Add(72 * time.Hour).Format(time.RFC3339)}}
	for _, test := range []struct {
		used      float64
		threshold int
		paused    bool
	}{{84.99, 85, false}, {85, 85, true}, {89.99, 0, false}, {90, 0, true}, {100, 100, false}} {
		account.Extra["opencode_go_weekly_used_percent"] = test.used
		delete(account.Credentials, "account_scheduling_threshold")
		if test.threshold != 0 {
			account.Credentials["account_scheduling_threshold"] = test.threshold
		}
		decision := EvaluateAccountSchedulingThreshold(account, map[string]int{PlatformOpenCodeGo: 90}, now)
		require.Equal(t, test.paused, decision.ShouldPause)
		if test.paused {
			require.Equal(t, now.Add(72*time.Hour), *decision.Until)
		}
		require.False(t, EvaluateAccountSchedulingThreshold(account, map[string]int{PlatformOpenCodeGo: 90}, now.Add(72*time.Hour)).ShouldPause)
	}
}
