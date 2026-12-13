package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type notificationTransportFunc func(*http.Request) (*http.Response, error)

func (f notificationTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestAdminNotificationTelegram(t *testing.T) {
	ctx := context.Background()
	dest := NotificationDestination{ID: "ch_1", ChatID: "-10001", BotToken: "synthetic-canary"}
	for _, tc := range []struct {
		name, body, status, reason string
		code                       int
	}{
		{"accepted", `{"ok":true}`, "accepted", "", 200},
		{"rejected", `{"ok":false,"description":"private-canary"}`, "failed", "target_rejected", 200},
		{"bad status", `{"ok":true}`, "failed", "target_rejected", 403},
		{"redirect", `{"ok":true}`, "failed", "target_rejected", 302},
		{"malformed", `{`, "unknown", "unknown", 200},
		{"missing result", `{}`, "unknown", "unknown", 200},
		{"oversized", `{"ok":true}` + strings.Repeat(" ", 64<<10), "unknown", "unknown", 200},
		{"limited", `{"ok":false,"parameters":{"retry_after":90}}`, "failed", "rate_limited", 429},
		{"timeout", ``, "unknown", "timeout", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := newNotificationTelegram()
			calls := 0
			link := "https://example.org/panel/admin/risk-control?log_id=5"
			sender.client.Transport = notificationTransportFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, "https", req.URL.Scheme)
				require.Equal(t, "api.telegram.org", req.URL.Host)
				require.Empty(t, req.URL.RawQuery)
				payload, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.JSONEq(t, `{"chat_id":"-10001","text":"sample","link_preview_options":{"is_disabled":true},"reply_markup":{"inline_keyboard":[[{"text":"查看审核记录","url":"`+link+`"}]]}}`, string(payload))
				if tc.code == 0 {
					return nil, context.DeadlineExceeded
				}
				return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(tc.body)),
					Header: http.Header{"Location": {"https://example.invalid/private-canary"}}}, nil
			})
			result := sender.send(ctx, dest, "sample", link)
			require.Equal(t, tc.status, result.Status)
			require.Equal(t, tc.reason, result.Reason)
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "canary")
			if tc.code == 429 {
				require.Greater(t, time.Until(sender.until[dest.ID]), 89*time.Second)
				require.Equal(t, "rate_limited", sender.send(ctx, dest, "sample", link).Reason)
			}
			require.Equal(t, 1, calls)
		})
	}
}

func TestAdminNotificationReviewURL(t *testing.T) {
	require.Equal(t, "https://example.org/sub/panel/admin/risk-control?log_id=7", riskReviewURL("https://example.org/sub/panel/", 7))
	for _, bad := range []string{"", "//example.org", "https:///a", "http://example.org", "https://a@host", "https://host/?private", "https://host/#fragment", `https://host/\a`} {
		require.Empty(t, riskReviewURL(bad, 7))
	}
	require.Empty(t, riskReviewURL("https://example.org", 1<<53))
}

type notificationRoutingStub struct {
	sub        RiskNotificationSubscription
	rev        int64
	dest       NotificationDestination
	last       []NotificationDeliveryResult
	cacheError error
}

func (r *notificationRoutingStub) Subscription(context.Context) (RiskNotificationSubscription, int64, error) {
	return r.sub, r.rev, nil
}

func (r *notificationRoutingStub) routes(context.Context, []string) ([]notificationRoute, error) {
	return []notificationRoute{{r.dest.ID, "email", r.dest.Version}, {"ch_b", "telegram", 1}}, nil
}

func (r *notificationRoutingStub) Resolve(context.Context, string) (NotificationDestination, error) {
	return r.dest, nil
}

func (r *notificationRoutingStub) Save(_ context.Context, _ string, _ int64, result NotificationDeliveryResult) error {
	r.last = append(r.last, result)
	return r.cacheError
}

func (r *notificationRoutingStub) Latest(context.Context, map[string]int64) (map[string]NotificationDeliveryResult, error) {
	return nil, r.cacheError
}

func newRoutingTestService() (*AdminNotificationService, *notificationRoutingStub) {
	store := &notificationRoutingStub{
		sub: RiskNotificationSubscription{Enabled: true, ChannelIDs: []string{"ch_a", "ch_b"}, Events: []string{"engine", "auto_ban"}},
		rev: 1, dest: NotificationDestination{ID: "ch_a", Type: "email", Version: 1, Enabled: true, Language: "en", Recipients: []string{"duty@example.org"}},
	}
	s := &AdminNotificationService{
		store: store, results: store, ctx: context.Background(),
		frontendURL: func(context.Context) string { return "https://example.org/panel" },
		emails:      make(chan notificationJob, 2), messages: make(chan notificationJob, 1), events: make(chan RiskAdminEvent, 1),
	}
	return s, store
}

func TestAdminNotificationIsolationAndNoReplay(t *testing.T) {
	ctx := context.Background()
	s, store := newRoutingTestService()
	event := RiskAdminEvent{Kind: "engine", LogID: 7, UserID: 11, CreatedAt: time.Now()}
	s.Enqueue(event)
	s.Enqueue(event)
	require.EqualValues(t, 1, s.dropped.Load())
	s.route(ctx, <-s.events)
	event.LogID++
	event.AutoBan = true
	s.route(ctx, event)
	require.Len(t, s.emails, 2)
	require.Len(t, s.messages, 1)
	require.EqualValues(t, 2, s.dropped.Load())
	require.Equal(t, "queue_full", store.last[0].Reason)
	first, second := <-s.emails, <-s.emails
	require.False(t, first.highlightBan)
	require.True(t, second.highlightBan)
	require.NotEqual(t, first.event.LogID, second.event.LogID)
	sends := 0
	s.sendEmail = func(_ context.Context, in NotificationEmailSendInput) error {
		sends++
		require.Equal(t, "en", in.Locale)
		require.Empty(t, in.SourceID)
		require.Zero(t, in.UserID)
		return nil
	}
	store.cacheError = errors.New("private-canary")
	s.deliver(ctx, first)
	s.deliver(ctx, second)
	require.Equal(t, 2, sends)
	require.Empty(t, s.LastResults(ctx, NotificationChannelsView{}))
	store.dest.Enabled = false
	s.deliver(ctx, second)
	store.dest.Enabled, store.dest.Version = true, 2
	s.deliver(ctx, second)
	store.dest.Version, store.dest.UpdatedAt = 1, event.CreatedAt.Add(time.Second)
	s.deliver(ctx, second)
	store.dest.UpdatedAt = time.Time{}
	store.dest.ID = "ch_b"
	s.deliver(ctx, second)
	store.dest.ID, store.dest.Type = "ch_a", "telegram"
	_, ok := s.current(ctx, second)
	require.False(t, ok)
	store.dest.Type = "email"
	store.rev++
	s.deliver(ctx, second)
	require.Equal(t, 2, sends)
	store.sub.UpdatedAt = event.CreatedAt.Add(time.Second)
	s.route(ctx, event)
	require.Empty(t, s.emails)
	store.sub.UpdatedAt = time.Time{}
	store.sub.Events = []string{"auto_ban"}
	s.route(ctx, first.event)
	require.Empty(t, s.emails)
	s.route(ctx, second.event)
	require.Len(t, s.emails, 1)
	store.sub.Enabled = false
	s.route(ctx, second.event)
	require.Len(t, s.emails, 1)
}

func TestAdminNotificationKeywordHitToSMTP(t *testing.T) {
	ctx := context.Background()
	server := startNotificationEmailTestSMTPServer(t)
	settings := newNotificationEmailMemorySettingRepo()
	require.NoError(t, settings.SetMultiple(ctx, server.settings()))
	require.NoError(t, settings.Set(ctx, SettingKeyFrontendURL, "https://example.org/panel"))
	cfg := defaultContentModerationConfig()
	cfg.Enabled, cfg.Mode = true, ContentModerationModePreBlock
	cfg.BaseURL, cfg.APIKeys = "https://example.invalid", []string{"synthetic"}
	cfg.BlockedKeywords = []string{"private-marker"}
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, settings.SetMultiple(ctx, map[string]string{
		SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: string(raw),
	}))
	fixture := newNotificationStoreFixture(t)
	fixture.repo.rows[SettingKeySMTPHost] = Setting{Value: server.settings()[SettingKeySMTPHost], UpdatedAt: fixture.now}
	view := fixture.saveChannels(t, 0, NotificationChannelInput{
		Type: "email", Name: "Duty", Enabled: true, Language: "en", Recipients: []string{"duty@example.invalid"},
	})
	fixture.saveSubscription(t, 0, RiskNotificationSubscription{
		Enabled: true, ChannelIDs: []string{view.Channels[0].ID}, Events: []string{"keyword"},
	}, SettingKeyAdminNotificationChannels, SettingKeySMTPHost)
	repo := &contentModerationTestRepo{}
	moderation := &ContentModerationService{
		settingRepo: settings, repo: repo, inputEncryptor: notificationTestEncryptor{},
		asyncQueue: make(chan contentModerationTask, 1),
	}
	email := NewEmailService(settings, nil)
	cache := &notificationRoutingStub{}
	s := NewAdminNotificationService(fixture.AdminNotificationStore, NewSettingService(settings, nil),
		NewNotificationEmailService(settings, email), email, cache, moderation)
	defer s.Stop(ctx)
	decision, err := moderation.Check(ctx, ContentModerationCheckInput{
		UserID: 42, UserEmail: "private-user@example.invalid", Protocol: ContentModerationProtocolOpenAIChat,
		Body: []byte(`{"messages":[{"role":"user","content":"private-marker original text"}]}`),
	})
	require.NoError(t, err)
	require.True(t, decision.Blocked)
	require.Len(t, moderation.asyncQueue, 1)
	task := <-moderation.asyncQueue
	require.NotNil(t, task.log)
	require.Zero(t, server.messageCount())
	moderation.persistContentModerationLog(ctx, task.config, task.log, task.inputHash, task.recordHash, task.applySideEffects)
	require.NotEmpty(t, task.log.EncryptedInput)
	require.Eventually(t, func() bool { return server.messageCount() == 1 }, 3*time.Second, 10*time.Millisecond)
	body := server.lastMessageBody(t)
	require.Contains(t, body, "Keyword match")
	require.Contains(t, body, "https://example.org/panel/admin/risk-control?log_id=1")
	for _, marker := range []string{"private-marker", "private-user", "original text", task.log.EncryptedInput} {
		require.NotContains(t, body, marker)
	}
}

func TestAdminNotificationSMTPAndChannelTest(t *testing.T) {
	ctx := context.Background()
	s, store := newRoutingTestService()
	smtpServer := startNotificationEmailTestSMTPServer(t)
	repo := newNotificationEmailMemorySettingRepo()
	require.NoError(t, repo.SetMultiple(ctx, smtpServer.settings()))
	smtp := NewEmailService(repo, nil)
	s.testEmail = smtp.SendEmail
	s.sendEmail = NewNotificationEmailService(repo, smtp).Send
	store.dest.Enabled = false
	_, err := s.TestChannel(ctx, store.dest.ID, 9)
	require.Error(t, err)
	require.Zero(t, smtpServer.messageCount())
	result, err := s.TestChannel(ctx, store.dest.ID, 1)
	require.NoError(t, err)
	require.Equal(t, "accepted", result.Status)
	require.Contains(t, smtpServer.lastMessageBody(t), "test notification")
	require.Empty(t, store.last)
	store.dest.Enabled = true
	for _, id := range []int64{20731, 20732} {
		s.route(ctx, RiskAdminEvent{Kind: "engine", UserID: 12, LogID: id, CreatedAt: time.Now()})
		require.Len(t, s.emails, 1)
		s.deliver(ctx, <-s.emails)
		<-s.messages
	}
	require.EqualValues(t, 3, smtpServer.messageCount())
	require.Contains(t, smtpServer.lastMessageBody(t), "https://example.org/panel/admin/risk-control?log_id=20732")
	require.Len(t, store.last, 2)
	for key := range repo.values {
		require.False(t, strings.HasPrefix(key, "notification_email_delivery:"))
	}
}

func TestAdminNotificationSMTPPartialAndListChange(t *testing.T) {
	s, store := newRoutingTestService()
	store.dest.Recipients = []string{"one@example.org", "two@example.org"}
	for _, change := range []bool{true, false} {
		var calls int
		s.testEmail = func(_ context.Context, recipient, _, _ string) error {
			calls++
			if change {
				store.dest.Version++
			}
			if recipient == "two@example.org" {
				return errors.New("private-canary")
			}
			return nil
		}
		result, err := s.TestChannel(context.Background(), store.dest.ID, store.dest.Version)
		require.NoError(t, err)
		require.Equal(t, "partial", result.Status)
		require.Equal(t, 1, result.Accepted)
		require.Equal(t, 1, result.Failed)
		if change {
			require.Equal(t, 1, calls)
		} else {
			require.Equal(t, 2, calls)
		}
	}
}

func TestAdminNotificationShutdownBounded(t *testing.T) {
	s, _ := newRoutingTestService()
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.telegram = newNotificationTelegram()
	started, release := make(chan struct{}), make(chan struct{})
	startNotificationWorker(s, s.events, time.Second, func(context.Context, RiskAdminEvent) {
		close(started)
		<-release
	})
	event := RiskAdminEvent{LogID: 1, CreatedAt: time.Now()}
	s.Enqueue(event)
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.Stop(ctx)
	close(release)
	s.workers.Wait()
	s.Enqueue(event)
	require.Empty(t, s.events)
}
