//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenCodeCapacityClassification(t *testing.T) {
	account := &Account{ID: 1, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey}
	repo, blocker := &oauth429RateLimitRepo{}, &runtimeBlockRecorder{}
	limits := &RateLimitService{accountRepo: repo, runtimeBlocker: blocker}
	svc := &OpenAIGatewayService{rateLimitService: limits}
	for _, status := range []int{400, 429} {
		for _, code := range []string{"ttft_admission_refused", "prefill_cap_refused", "overloaded"} {
			for _, raw := range []string{`{"error":{"code":"` + code + `"}}`, `{"response":{"error":{"message":"Upstream request failed: [` + code + `] retry shortly"}}}`} {
				body := []byte(raw)
				require.True(t, isOpenCodeCapacityRefused(account, status, body))
				require.True(t, svc.shouldFailoverOpenAIUpstreamResponse(account, status, "", body))
				require.True(t, shouldFailoverOpenAIPassthroughResponse(account, status, body))
				require.False(t, svc.handleOpenAIAccountUpstreamError(context.Background(), account, status, nil, body))
				require.False(t, limits.HandleUpstreamError(context.Background(), account, status, nil, body))
				failure := svc.newOpenAIAccountFailoverError(account, status, nil, body, "", false, false)
				require.True(t, failure.IsOpenAICapacityShed())
				require.False(t, failure.ShouldReportAccountScheduleFailure())
				require.Equal(t, status, failure.StatusCode)
				require.Equal(t, 429, failure.ClientStatusCode)
				require.Equal(t, 3, failure.SameAccountRetryMax)
				require.True(t, failure.RetryableOnSameAccount)
				require.False(t, svc.newOpenAIAccountFailoverError(account, status, nil, body, "", true, true).RetryableOnSameAccount)
			}
		}
	}
	require.Zero(t, repo.setRateLimitedCalls)
	require.Zero(t, repo.setModelRateLimitCalls)
	require.Empty(t, blocker.accounts)
	for _, raw := range []string{`{"error":{"error":{"code":"overloaded"}}}`, `{"error":{"cause":{"error":{"code":"overloaded"}}}}`, `{"error":{"message":"Upstream request failed: {\"error\":{\"code\":\"overloaded\"}}"}}`} {
		require.True(t, isOpenCodeCapacityRefused(account, 400, []byte(raw)))
		require.False(t, isOpenCodeCapacityRefused(account, 429, []byte(raw)))
	}
	for _, raw := range []string{`{"error":{"code":"model_not_found","error":{"code":"overloaded"}}}`, `{"error":{"code":"overloaded","message":"context_length_exceeded"}}`, `{"error":{"type":"invalid_request_error","param":"input","message":"[overloaded]"}}`, `{"error":{"message":"echo [overloaded]"}}`, `{"error":{"type":"overloaded"}}`, `{"request":{"error":{"code":"overloaded"}}}`, `{"error":{"code":"overloaded"}`} {
		require.False(t, isOpenCodeCapacityRefused(account, 400, []byte(raw)), raw)
	}
	body := []byte(`{"error":{"type":" SERVER_ERROR ","message":" The inference service is overloaded. Please try again later. "}}`)
	require.True(t, isOpenCodeCapacityRefused(account, 429, body))
	require.False(t, isOpenCodeCapacityRefused(account, 503, body))
	for _, other := range []*Account{nil, {Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, {Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModeZen}}} {
		require.False(t, isOpenCodeCapacityRefused(other, 429, body))
	}
	for _, code := range []string{"insufficient_quota", "quota_exceeded", "usage_limit_reached"} {
		body := []byte(`{"error":{"code":"` + code + `","message":"[overloaded]"}}`)
		require.Equal(t, openCodeQuota, classifyOpenCodeFailure(account, 429, body))
		failure := svc.newOpenAIAccountFailoverError(account, 429, nil, body, "", false, true)
		require.False(t, failure.RetryableOnSameAccount)
		require.False(t, failure.RequestScopedTransient)
		require.NotEqual(t, 503, failure.ClientStatusCode)
	}
}

func TestOpenCodeCapacityRetryDelay(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		seconds, millis, hint string
		want                  time.Duration
	}{
		{"", "", "", 500 * time.Millisecond}, {"0.75", "1100", "1.9", 1900 * time.Millisecond}, {"3", "4200", "1", 4200 * time.Millisecond},
		{now.Add(5 * time.Second).Format(http.TimeFormat), "", "", 5 * time.Second}, {now.Add(-time.Second).Format(http.TimeFormat), "", "", 500 * time.Millisecond},
		{"30", "", "", 30 * time.Second}, {"30.1", "", "", 0}, {"-1", "", "", 0}, {"NaN", "", "", 0}, {"", "Inf", "", 0}, {"1e999", "", "", 0}, {"", "", "31", 0}, {"", "", "-2", 0},
	} {
		headers := http.Header{"Retry-After": {test.seconds}, "Retry-After-Ms": {test.millis}}
		got, ok := openCodeCapacityRetryDelay(headers, []byte(`{"error":{"message":"[overloaded] retry shortly (after `+test.hint+` s)"}}`), now)
		require.Equal(t, test.want > 0, ok, test.seconds)
		require.Equal(t, test.want, got)
	}
}
