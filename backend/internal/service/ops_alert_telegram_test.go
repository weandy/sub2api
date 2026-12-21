package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type stubTelegramAlertStore struct {
	destinations []NotificationDestination
	err          error
}

func (s *stubTelegramAlertStore) Subscription(context.Context) (RiskNotificationSubscription, int64, error) {
	return RiskNotificationSubscription{}, 0, nil
}

func (s *stubTelegramAlertStore) routes(context.Context, []string) ([]notificationRoute, error) {
	return nil, nil
}

func (s *stubTelegramAlertStore) Resolve(context.Context, string) (NotificationDestination, error) {
	return NotificationDestination{}, nil
}

func (s *stubTelegramAlertStore) EnabledTelegramDestinations(context.Context) ([]NotificationDestination, error) {
	return s.destinations, s.err
}

type opsAlertRoundTripFunc func(*http.Request) (*http.Response, error)

func (f opsAlertRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestOpsAlertEvaluator_MaybeSendAlertTelegram(t *testing.T) {
	firedAt := time.Date(2026, 12, 21, 7, 15, 0, 0, time.UTC)
	resolvedAt := firedAt.Add(3 * time.Minute)
	rule := &OpsAlertRule{
		ID:         16,
		Name:       "上游错误率过高",
		Severity:   "P1",
		MetricType: "upstream_error_rate",
		Operator:   ">",
		Threshold:  15,
	}
	event := &OpsAlertEvent{
		ID:             99,
		RuleID:         16,
		Severity:       "P1",
		Status:         OpsAlertStatusFiring,
		Description:    "upstream_error_rate > 15.00 (current 24.50) over last 5m",
		MetricValue:    float64Ptr(24.5),
		ThresholdValue: float64Ptr(15),
		FiredAt:        firedAt,
	}

	var sent []string
	svc := &OpsAlertEvaluatorService{}
	svc.SetOpsAlertNotifier(func(_ context.Context, text string) int {
		sent = append(sent, text)
		return 1
	})

	// 1. Firing alert pushes Telegram text with CST timestamp and details.
	count := svc.maybeSendAlertTelegram(context.Background(), &OpsAlertRuntimeSettings{}, rule, event, false)
	require.Equal(t, 1, count)
	require.Len(t, sent, 1)
	require.Contains(t, sent[0], "[运维告警][P1] 上游错误率过高")
	require.Contains(t, sent[0], "状态: 触发中")
	require.Contains(t, sent[0], "upstream_error_rate (24.50 > 15.00)")
	require.Contains(t, sent[0], "2026-12-21 15:15:00 CST")

	// 2. Resolved alert pushes recovery notice.
	resolvedEvent := *event
	resolvedEvent.Status = OpsAlertStatusResolved
	resolvedEvent.ResolvedAt = &resolvedAt
	count = svc.maybeSendAlertTelegram(context.Background(), &OpsAlertRuntimeSettings{}, rule, &resolvedEvent, true)
	require.Equal(t, 1, count)
	require.Len(t, sent, 2)
	require.Contains(t, sent[1], "[告警恢复][P1] 上游错误率过高")
	require.Contains(t, sent[1], "状态: 已恢复")
	require.Contains(t, sent[1], "2026-12-21 15:18:00 CST")

	// 3. Global silencing suppresses Telegram alert.
	silenced := &OpsAlertRuntimeSettings{
		Silencing: OpsAlertSilencingSettings{
			Enabled:            true,
			GlobalUntilRFC3339: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		},
	}
	count = svc.maybeSendAlertTelegram(context.Background(), silenced, rule, event, false)
	require.Equal(t, 0, count)
	require.Len(t, sent, 2)
}

func TestAdminNotificationService_NotifyOpsAlert(t *testing.T) {
	var capturedChatID string
	var capturedText string
	var capturedPath string

	tg := newNotificationTelegram()
	tg.client = &http.Client{
		Transport: opsAlertRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			capturedPath = req.URL.Path
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			var payload map[string]any
			require.NoError(t, json.Unmarshal(body, &payload))
			capturedChatID, _ = payload["chat_id"].(string)
			capturedText, _ = payload["text"].(string)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":1}}`)),
			}, nil
		}),
	}

	svc := &AdminNotificationService{
		store: &stubTelegramAlertStore{
			destinations: []NotificationDestination{
				{
					ID:       "ch_00000000000000000000000000000001",
					Type:     "telegram",
					Enabled:  true,
					ChatID:   "540683093",
					BotToken: "123456:test_synthetic_token",
					Version:  1,
				},
			},
		},
		telegram: tg,
	}

	accepted := svc.NotifyOpsAlert(context.Background(), "[运维告警][P1] 上游错误率过高")
	require.Equal(t, 1, accepted)
	require.Equal(t, "/bot123456:test_synthetic_token/sendMessage", capturedPath)
	require.Equal(t, "540683093", capturedChatID)
	require.Equal(t, "[运维告警][P1] 上游错误率过高", capturedText)
}
