//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpsUsageInsightsReadModeOnlyOnOptIn(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		raw  string
		err  error
		want string
	}{
		{"", nil, "hide"}, {"HIDE", nil, "hide"}, {"collapse", nil, "collapse"},
		{"hide", nil, "hide"}, {"collapse", errors.New("read failed"), "hide"},
	} {
		repo := &settingRepoStub{values: map[string]string{SettingKeyErrorRequestsBalanceMode: tc.raw}, err: tc.err}
		svc := &OpsService{settingRepo: repo}
		filter := &OpsErrorLogFilter{BalanceMode: "client override", Page: 2}
		plain, err := svc.usageErrorFilter(ctx, filter)
		require.NoError(t, err)
		require.Same(t, filter, plain)
		require.Zero(t, repo.getValueCalls)
		filter.UsageInsights = true
		copied, err := svc.usageErrorFilter(ctx, filter)
		require.NoError(t, err)
		require.Equal(t, tc.want, copied.BalanceMode)
		require.Equal(t, 2, copied.Page)
		require.Equal(t, "client override", filter.BalanceMode)
		require.Equal(t, 1, repo.getValueCalls)
		cancelled, stop := context.WithCancel(ctx)
		stop()
		_, err = svc.usageErrorFilter(cancelled, filter)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, 1, repo.getValueCalls)
	}
}
