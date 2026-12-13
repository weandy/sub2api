package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNotificationEmailRiskAdminRegistrationAndFixedPreview(t *testing.T) {
	ctx := context.Background()
	settings := newNotificationEmailMemorySettingRepo()
	require.NoError(t, settings.Set(ctx, SettingKeySiteName, "private-marker"))
	svc := NewNotificationEmailService(settings, nil)
	const event = NotificationEmailEventContentModerationAdminAlert
	require.Equal(t, "content_moderation.admin_alert", event)
	var info NotificationEmailEventInfo
	for _, item := range svc.ListEventInfos() {
		if item.Event == event {
			info = item
		}
	}
	require.Equal(t, event, info.Event)
	require.False(t, info.Optional)
	require.Equal(t, "risk_control", info.Category)
	for _, key := range []string{
		"recipient_name", "recipient_email", "user_email", "group_name", "model", "upstream_message", "input_excerpt",
		"encrypted_input", "input_hash", "matched_keyword", "report_html", "unsubscribe_url", "reset_url",
	} {
		require.NotContains(t, info.Placeholders, key)
		_, err := svc.UpdateTemplate(ctx, event, "zh", "Subject", "{{"+key+"}}")
		require.ErrorContains(t, err, "unsupported placeholder")
	}
	for _, key := range info.Placeholders {
		require.False(t, notificationEmailRawHTMLAllowed(event, key))
	}
	for _, locale := range []string{"en", "zh"} {
		preview, err := svc.PreviewTemplate(ctx, NotificationEmailPreviewInput{
			Event: event, Locale: locale,
			Variables: map[string]string{"alert_title": "private-marker", "review_url": "https://example.invalid/private-marker"},
		})
		require.NoError(t, err)
		require.Contains(t, preview.Subject, "#20731")
		require.Contains(t, preview.HTML, "https://example.com/admin/risk-control?log_id=20731")
		require.Contains(t, preview.HTML, "98.56%")
		require.NotContains(t, preview.Subject+preview.HTML, "private-marker")
		require.NotContains(t, preview.HTML, "{{")
		if locale == "zh" {
			require.Contains(t, preview.Subject, "审核引擎命中")
		} else {
			require.Contains(t, preview.Subject, "Moderation engine hit")
		}
	}
}

func TestNotificationEmailRiskAdminUsesOnlyControlledVariables(t *testing.T) {
	ctx := context.Background()
	settings := newNotificationEmailMemorySettingRepo()
	require.NoError(t, settings.Set(ctx, SettingKeySiteName, "<Synthetic>\r\nSite"))
	svc := NewNotificationEmailService(settings, nil)
	event := RiskAdminEvent{
		LogID: 319, UserID: 42, Kind: "engine", CreatedAt: time.Date(2026, 6, 1, 13, 14, 15, 0, time.UTC),
		AutoBan: true, Observed: true, Category: "violence", Score: 0.99, HasScore: true, ViolationCount: 4, BanThreshold: 4,
	}
	const reviewURL = "https://example.invalid/deployment/admin/risk-control?log_id=319"
	for _, test := range []struct {
		locale, title, source, action string
		highlight                     bool
	}{
		{"zh", "用户已自动封禁", "审核引擎命中", "观察命中，已放行，账户已自动封禁", true},
		{"zh", "观察模式命中", "审核引擎命中", "观察命中，已放行，账户已自动封禁", false},
		{"en", "Account automatically disabled", "Moderation engine hit", "Allowed in observe mode. Account automatically disabled", true},
		{"en", "Observe mode hit", "Moderation engine hit", "Allowed in observe mode. Account automatically disabled", false},
	} {
		input := event.EmailInput(test.locale, "synthetic-admin@example.com", reviewURL, test.highlight)
		require.Equal(t, NotificationEmailEventContentModerationAdminAlert, input.Event)
		require.Equal(t, test.locale, input.Locale)
		require.Equal(t, "synthetic-admin@example.com", input.RecipientEmail)
		require.Zero(t, input.UserID)
		require.Empty(t, input.RecipientName)
		require.Empty(t, input.RawHTMLVariables)
		require.Empty(t, input.SourceID)
		require.Empty(t, input.SourceType)
		input.Variables = map[string]string{"moderation_category": "private-marker", "user_id": "private-marker", "recipient_email": "private-marker"}
		input.RawHTMLVariables = map[string]string{"moderation_source": "<script>private-marker</script>"}
		variables := svc.runtimeVariables(ctx, input.Event, input.Locale, input)
		tmpl, err := svc.GetTemplate(ctx, input.Event, input.Locale)
		require.NoError(t, err)
		require.Len(t, variables, len(tmpl.Placeholders))
		for _, name := range tmpl.Placeholders {
			require.Contains(t, variables, name)
		}
		rendered, err := renderNotificationEmail(input.Event, tmpl.Subject, tmpl.HTML, variables, input.RawHTMLVariables)
		require.NoError(t, err)
		require.Contains(t, rendered.Subject, test.title+" #319")
		require.NotContains(t, rendered.Subject, "\n")
		require.NotContains(t, rendered.Subject, "\r")
		for _, expected := range []string{test.action, test.source, "99.00%", "2026-06-01T13:14:15Z", reviewURL, "&lt;Synthetic&gt;"} {
			require.Contains(t, rendered.HTML, expected)
		}
		require.NotContains(t, rendered.HTML, "private-marker")
		require.NotContains(t, rendered.HTML, input.RecipientEmail)
		require.NotContains(t, rendered.HTML, "<Synthetic>")
	}
}

func TestNotificationEmailRiskAdminNoSamplesOrDeliveryKeys(t *testing.T) {
	ctx := context.Background()
	settings := newNotificationEmailMemorySettingRepo()
	smtp := startNotificationEmailTestSMTPServer(t)
	require.NoError(t, settings.SetMultiple(ctx, smtp.settings()))
	svc := NewNotificationEmailService(settings, NewEmailService(settings, nil))
	const recipient = "synthetic-admin@example.com"
	const event = NotificationEmailEventContentModerationAdminAlert
	svc.RememberRecipientLocale(ctx, 42, recipient, "en")
	official, err := svc.GetTemplate(ctx, event, "zh")
	require.NoError(t, err)
	custom, err := svc.UpdateTemplate(ctx, event, "zh", "{{alert_title}} #{{log_id}}",
		`<p>中文模板 {{log_id}} / {{moderation_source}} / {{moderation_action}}</p><p>{{user_id}}|{{moderation_category}}|{{moderation_score}}|{{violation_count}}|{{ban_threshold}}|{{review_url}}</p>`)
	require.NoError(t, err)
	require.True(t, custom.IsCustom)
	record := RiskAdminEvent{LogID: 92, Kind: "hash", CreatedAt: time.Now()}
	input := record.EmailInput("zh", recipient, "", true)
	input.SourceID, input.SourceType = "92", "unexpected"
	input.Variables = map[string]string{"review_url": "https://example.invalid/private-marker", "moderation_score": "private-marker"}
	for range 2 {
		require.NoError(t, svc.Send(ctx, input))
		require.Equal(t, `<p>中文模板 92 / 哈希拦截 / 已拦截</p><p>|||||</p>`, strings.TrimSpace(smtp.lastMessageBody(t)))
	}
	require.Equal(t, int64(2), smtp.messageCount())
	saved, err := settings.GetAll(ctx)
	require.NoError(t, err)
	for key := range saved {
		require.False(t, strings.HasPrefix(key, notificationEmailDeliveryKeyPrefix))
	}
	restored, err := svc.RestoreOfficialTemplate(ctx, event, "zh")
	require.NoError(t, err)
	require.Equal(t, official, restored)
	for _, reviewURL := range []string{"", "javascript:private-marker", "http://example.invalid/private-marker"} {
		variables := svc.runtimeVariables(ctx, event, "zh", record.EmailInput("zh", recipient, reviewURL, false))
		for _, key := range []string{"user_id", "moderation_category", "moderation_score", "violation_count", "ban_threshold"} {
			require.Empty(t, variables[key])
			require.Equal(t, "none", variables[key+"_display"])
		}
		require.Empty(t, variables["review_url"])
		require.Equal(t, "none", variables["review_display"])
		rendered, err := renderNotificationEmail(event, official.Subject, official.HTML, variables, nil)
		require.NoError(t, err)
		require.Contains(t, rendered.HTML, "#92")
		require.NotContains(t, rendered.HTML, "private-marker")
		require.NotContains(t, rendered.HTML, "20731")
		require.NotContains(t, rendered.HTML, "example.com")
	}
}

type riskAdminFailingSMTPSettings struct {
	*notificationEmailMemorySettingRepo
}

func (settings riskAdminFailingSMTPSettings) GetMultiple(context.Context, []string) (map[string]string, error) {
	return nil, errors.New("synthetic-admin@example.com private-marker")
}

func TestNotificationEmailRiskAdminFailureSanitization(t *testing.T) {
	ctx := context.Background()
	settings := riskAdminFailingSMTPSettings{newNotificationEmailMemorySettingRepo()}
	svc := NewNotificationEmailService(settings, NewEmailService(settings, nil))
	record := RiskAdminEvent{LogID: 39, Kind: "cyber_policy", CreatedAt: time.Now()}
	input := record.EmailInput("zh", "synthetic-admin@example.com", "", false)
	err := svc.Send(ctx, input)
	require.Error(t, err)
	require.True(t, isNotificationEmailDeliveryError(err))
	require.False(t, shouldFallbackNotificationEmail(err))
	require.NotContains(t, err.Error(), "private-marker")
	require.NotContains(t, err.Error(), input.RecipientEmail)
	require.NotContains(t, fmt.Sprintf("%+v", errors.Unwrap(err)), "private-marker")
	require.NoError(t, settings.Set(ctx, notificationEmailTemplateKey(input.Event, "zh"), `{"subject":"Alert","html":"{{private_marker}}"}`))
	err = svc.Send(ctx, input)
	require.Error(t, err)
	require.False(t, shouldFallbackNotificationEmail(err))
	require.NotContains(t, err.Error(), "private_marker")
	require.ErrorIs(t, riskAdminEmailResult(fmt.Errorf("private-marker: %w", context.DeadlineExceeded)), context.DeadlineExceeded)
	require.ErrorIs(t, riskAdminEmailResult(ErrEmailNotConfigured), ErrEmailNotConfigured)
}
