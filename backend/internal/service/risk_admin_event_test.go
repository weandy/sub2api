package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRiskAdminEventModerationPaths(t *testing.T) {
	previous := slog.Default()
	var output bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for _, test := range []struct {
		name, mode, action, kind string
		trusted, clean, failed   bool
	}{
		{name: "block", mode: "pre_block", action: "block", kind: "engine"},
		{name: "observe", mode: "observe", action: "allow", kind: "engine"},
		{name: "keyword", mode: "pre_block", action: "keyword_block", kind: "keyword"},
		{name: "hash", mode: "pre_block", action: "hash_block", kind: "hash"},
		{name: "observe hash", mode: "observe", action: "hash_block", kind: "hash"},
		{name: "trusted block", mode: "pre_block", action: "block", trusted: true},
		{name: "trusted observe", mode: "observe", action: "allow", trusted: true},
		{name: "trusted keyword", mode: "pre_block", action: "keyword_block", trusted: true},
		{name: "trusted hash", mode: "observe", action: "hash_block", trusted: true},
		{name: "clean", mode: "observe", action: "allow", clean: true},
		{name: "failed", mode: "observe", action: "error", failed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			cfg := defaultContentModerationConfig()
			cfg.Enabled, cfg.Mode = true, test.mode
			cfg.BaseURL, cfg.APIKeys = "https://example.invalid", []string{"synthetic"}
			cfg.RecordNonHits = test.clean || test.failed
			cfg.PreHashCheckEnabled = test.action == "hash_block"
			if test.action == "keyword_block" {
				cfg.BlockedKeywords = []string{"private-marker"}
			}
			raw, err := json.Marshal(cfg)
			require.NoError(t, err)
			settings := &contentModerationTestSettingRepo{values: map[string]string{
				SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: string(raw),
			}}
			if test.trusted {
				settings.values[SettingKeyCyberPolicyUserAllowlist] = "42"
			}
			repo := &banCountArgsTestRepo{}
			hashes := &contentModerationTestHashCache{hasResultUsed: true, hasResult: true}
			svc := &ContentModerationService{
				settingRepo: settings, repo: repo, hashCache: hashes,
				asyncQueue: make(chan contentModerationTask, 1), keyHealth: make(map[string]*contentModerationKeyHealth),
				httpClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					status, score := http.StatusOK, 0.9856
					if test.clean {
						score = 0.1
					}
					if test.failed {
						status = http.StatusBadRequest
					}
					body := fmt.Sprintf(`{"model":"private-marker","results":[{"category_scores":{"violence":%f}}]}`, score)
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				})},
			}
			var events []RiskAdminEvent
			svc.SetRiskAdminNotifier(func(event RiskAdminEvent) { events = append(events, event) })
			decision, err := svc.Check(ctx, ContentModerationCheckInput{
				UserID: 42, UserEmail: "private-marker@example.com", Model: "private-marker", GroupName: "private-marker",
				Protocol: ContentModerationProtocolOpenAIChat, Body: []byte(`{"messages":[{"role":"user","content":"private-marker"}]}`),
			})
			require.NoError(t, err)
			require.Equal(t, !test.trusted && (test.mode == "pre_block" || test.action == "hash_block"), decision.Blocked)
			require.Len(t, svc.asyncQueue, 1)
			task := <-svc.asyncQueue
			if task.log != nil {
				svc.persistContentModerationLog(ctx, task.config, task.log, task.inputHash, task.recordHash, task.applySideEffects)
			} else {
				delay := 1
				svc.checkSync(ctx, task.input, svc.runtimeSnapshot.Load().config, task.content, task.inputHash, &delay, false)
			}
			require.NotContains(t, output.String(), "private-marker")
			logs := repo.snapshotLogs()
			require.Len(t, logs, 1)
			if test.trusted {
				require.Equal(t, ContentModerationModeRiskControlLogOnly, logs[0].Mode)
			} else {
				require.Equal(t, test.action, logs[0].Action)
			}
			if test.kind == "" {
				require.Empty(t, events)
				require.Empty(t, repo.snapshotCountCalls())
				require.Empty(t, hashes.snapshotRecorded())
				return
			}
			require.Len(t, events, 1)
			event := events[0]
			require.Equal(t, test.kind, event.Kind)
			require.Equal(t, logs[0].ID, event.LogID)
			require.Equal(t, logs[0].CreatedAt.UTC(), event.CreatedAt)
			require.Equal(t, int64(42), event.UserID)
			require.Equal(t, test.action == "allow", event.Observed)
			require.False(t, event.AutoBan)
			require.NotContains(t, fmt.Sprintf("%+v", event), "private-marker")
			text := event.TelegramText(true)
			require.Contains(t, text, "#1")
			require.NotContains(t, text, "private-marker")
			require.NotContains(t, text, task.inputHash)
			require.Equal(t, text, event.TelegramText(false))
			if event.Observed {
				require.Contains(t, text, "观察命中，已放行")
			} else {
				require.Contains(t, text, "已拦截")
			}
			if test.kind == "engine" {
				require.Equal(t, []string{task.inputHash}, hashes.snapshotRecorded())
				require.Contains(t, text, "暴力内容")
				require.Contains(t, text, "98.56%")
			} else {
				require.Empty(t, hashes.snapshotRecorded())
				require.NotContains(t, text, "评分")
				require.False(t, event.HasScore)
			}
			if test.kind == "hash" {
				require.Empty(t, repo.snapshotCountCalls())
				require.NotContains(t, text, "窗口")
			} else {
				require.Equal(t, []bool{false}, repo.snapshotCountCalls())
				require.Equal(t, 1, event.ViolationCount)
				require.Equal(t, cfg.BanThreshold, event.BanThreshold)
			}
		})
	}
}

func TestRiskAdminEventCleanCache(t *testing.T) {
	var calls atomic.Int32
	repo := &contentModerationTestRepo{}
	svc := &ContentModerationService{
		repo: repo, keyHealth: make(map[string]*contentModerationKeyHealth),
		httpClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"results":[{"category_scores":{"violence":0.1}}]}`)),
			}, nil
		})},
	}
	svc.SetRiskAdminNotifier(func(RiskAdminEvent) { t.Fatal("clean input triggered a notification") })
	cfg := defaultContentModerationConfig()
	cfg.BaseURL, cfg.APIKeys = "https://example.invalid", []string{"synthetic"}
	content := ContentModerationInput{Text: "synthetic clean input"}
	for range 2 {
		decision := svc.checkSync(context.Background(), ContentModerationCheckInput{}, cfg, content, content.Hash(), nil, true)
		require.True(t, decision.Allowed)
	}
	require.Equal(t, int32(1), calls.Load())
	require.Empty(t, repo.snapshotLogs())
}

func TestRiskAdminEventCountsRepeatedHitsAndOnlyReportsNewBans(t *testing.T) {
	ctx := context.Background()
	repo := &banCountArgsTestRepo{}
	users := &contentModerationTestUserRepo{user: &User{ID: 42, Role: RoleUser, Status: StatusActive}}
	cache := &contentModerationTestAuthCacheInvalidator{}
	smtp := startNotificationEmailTestSMTPServer(t)
	settings := newNotificationEmailMemorySettingRepo()
	require.NoError(t, settings.SetMultiple(ctx, smtp.settings()))
	email := NewEmailService(settings, nil)
	NewNotificationEmailService(settings, email)
	svc := &ContentModerationService{settingRepo: settings, repo: repo, userRepo: users, authCacheInvalidator: cache, emailService: email}
	cfg := defaultContentModerationConfig()
	cfg.BanThreshold = 2
	input := ContentModerationCheckInput{UserID: 42, UserEmail: "synthetic-user@example.com"}
	var events []RiskAdminEvent
	svc.SetRiskAdminNotifier(func(event RiskAdminEvent) {
		require.Len(t, repo.snapshotLogs(), int(event.LogID))
		require.True(t, repo.snapshotLogs()[event.LogID-1].EmailSent)
		events = append(events, event)
	})
	for index, wantBan := range []bool{false, true, false, true} {
		if index == 3 {
			_, err := svc.UnbanUser(ctx, input.UserID)
			require.NoError(t, err)
		}
		record := svc.buildLog(input, cfg, ContentModerationActionKeywordBlock, true, "keyword", 1, nil, "identical input", nil, nil, "")
		svc.persistContentModerationLog(ctx, cfg, record, "same hash", false, true)
		require.Len(t, events, index+1)
		require.Equal(t, index+1, record.ViolationCount)
		require.Equal(t, index > 0, record.AutoBanned)
		require.Equal(t, index+1, events[index].ViolationCount)
		require.Equal(t, int64(index+1), events[index].LogID)
		require.Equal(t, wantBan, events[index].AutoBan)
	}
	require.Len(t, repo.snapshotCountCalls(), 4)
	require.Equal(t, []int64{42, 42, 42}, cache.userIDs)
	require.Len(t, users.updated, 3)
	require.Equal(t, int64(6), smtp.messageCount())
	require.Contains(t, smtp.lastMessage(), input.UserEmail)
	require.Contains(t, smtp.lastMessageBody(t), "Account disabled")
	ban := events[1]
	require.Contains(t, ban.TelegramText(true), "用户已自动封禁 #2")
	require.Contains(t, ban.TelegramText(true), "来源：关键词拦截")
	require.Contains(t, ban.TelegramText(false), "关键词拦截 #2")
	require.Contains(t, ban.TelegramText(false), "已拦截，账户已自动封禁")
	require.NotContains(t, events[2].TelegramText(true), "自动封禁")
}

type riskAdminFailedUpdateRepo struct{ contentModerationTestUserRepo }

func (repo *riskAdminFailedUpdateRepo) Update(context.Context, *User, UserUpdateFields) error {
	return errors.New("synthetic update failure")
}

func TestRiskAdminEventSkippedAndFailedBans(t *testing.T) {
	for _, users := range []UserRepository{
		&contentModerationTestUserRepo{user: &User{Role: RoleAdmin, Status: StatusActive}},
		&contentModerationTestUserRepo{},
		&riskAdminFailedUpdateRepo{contentModerationTestUserRepo{user: &User{Role: RoleUser, Status: StatusActive}}},
	} {
		svc := &ContentModerationService{repo: &contentModerationTestRepo{}, userRepo: users}
		var events []RiskAdminEvent
		svc.SetRiskAdminNotifier(func(event RiskAdminEvent) { events = append(events, event) })
		cfg := defaultContentModerationConfig()
		cfg.BanThreshold = 1
		svc.persistContentModerationLog(context.Background(), cfg, newContentModerationFlaggedLog(42), "", false, true)
		require.Len(t, events, 1)
		require.False(t, events[0].AutoBan)
	}
}

func TestRiskAdminEventUpstreamRefusals(t *testing.T) {
	for _, test := range []struct {
		name, kind                         string
		trusted, logOnly, exclude, counted bool
	}{
		{name: "cyber ban", kind: "cyber_policy", counted: true},
		{name: "cyber excluded from counting", kind: "cyber_policy", exclude: true},
		{name: "cyber log only", kind: "cyber_policy", logOnly: true},
		{name: "cyber trusted", kind: "cyber_policy", trusted: true, exclude: true},
		{name: "image evidence", kind: "image_safety"},
		{name: "image trusted", kind: "image_safety", trusted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings := &contentModerationTestSettingRepo{values: map[string]string{
				SettingKeyRiskControlEnabled:      "true",
				SettingKeyContentModerationConfig: fmt.Sprintf(`{"auto_ban_enabled":true,"ban_threshold":1,"cyber_policy_exclude_from_ban_count":%t}`, test.exclude),
			}}
			if test.trusted {
				settings.values[SettingKeyCyberPolicyUserAllowlist] = "42"
			}
			repo := &banCountArgsTestRepo{}
			users := &contentModerationTestUserRepo{user: &User{ID: 42, Role: RoleUser, Status: StatusActive}}
			svc := &ContentModerationService{settingRepo: settings, repo: repo, userRepo: users}
			var events []RiskAdminEvent
			svc.SetRiskAdminNotifier(func(event RiskAdminEvent) { events = append(events, event) })
			if test.kind == "image_safety" {
				svc.RecordImageSafetyEvent(context.Background(), ImageSafetyRecordInput{
					UserID: 42, UserEmail: "private-marker@example.com", Prompt: "private-marker", UpstreamMessage: "private-marker",
				})
			} else {
				svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
					UserID: 42, LogOnly: test.logOnly, UpstreamBody: "private-marker", Model: "private-marker",
				})
			}
			require.Len(t, repo.snapshotLogs(), 1)
			require.Equal(t, test.counted, len(repo.snapshotCountCalls()) == 1)
			require.Equal(t, test.counted, users.user.Status == StatusDisabled)
			if test.trusted || test.logOnly {
				require.Empty(t, events)
				return
			}
			require.Len(t, events, 1)
			event := events[0]
			require.Equal(t, test.kind, event.Kind)
			require.Equal(t, test.counted, event.AutoBan)
			require.Equal(t, test.counted, event.ViolationCount == 1)
			require.False(t, event.HasScore)
			require.NotContains(t, fmt.Sprintf("%+v", event), "private-marker")
			text := event.TelegramText(true)
			require.Contains(t, text, "上游拒绝")
			if test.kind == "image_safety" {
				require.Contains(t, text, "仅留证")
			}
			if !test.counted {
				require.NotContains(t, text, "窗口")
			}
		})
	}
}

type riskAdminCyberEmailRepo struct {
	contentModerationTestRepo
	marked []int64
}

func (repo *riskAdminCyberEmailRepo) UpdateLogEmailSent(_ context.Context, id int64, sent bool) error {
	if sent {
		repo.marked = append(repo.marked, id)
	}
	return nil
}

func TestRiskAdminEventCyberEnqueueFailurePreservesUserEmail(t *testing.T) {
	ctx := context.Background()
	smtp := startNotificationEmailTestSMTPServer(t)
	settings := newNotificationEmailMemorySettingRepo()
	require.NoError(t, settings.SetMultiple(ctx, smtp.settings()))
	require.NoError(t, settings.Set(ctx, SettingKeyRiskControlEnabled, "true"))
	email := NewEmailService(settings, nil)
	NewNotificationEmailService(settings, email)
	repo := &riskAdminCyberEmailRepo{}
	svc := &ContentModerationService{settingRepo: settings, repo: repo, emailService: email}
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var calls int
	svc.SetRiskAdminNotifier(func(event RiskAdminEvent) {
		calls++
		require.Len(t, repo.snapshotLogs(), 1)
		require.Equal(t, int64(1), event.LogID)
		require.Zero(t, smtp.messageCount())
		panic("private-marker")
	})
	svc.RecordCyberPolicyEvent(ctx, CyberPolicyRecordInput{UserID: 42, UserEmail: "synthetic-user@example.com", UpstreamMessage: "private-marker"})
	require.Equal(t, 1, calls)
	require.Equal(t, int64(1), smtp.messageCount())
	require.Equal(t, []int64{1}, repo.marked)
	require.Contains(t, output.String(), "content_moderation.admin_enqueue_failed")
	require.NotContains(t, output.String(), "private-marker")
	require.NotContains(t, output.String(), "synthetic-user@example.com")
}

func TestRiskAdminEventUserEmailFailuresDoNotLogSensitiveValues(t *testing.T) {
	ctx := context.Background()
	settings := newNotificationEmailMemorySettingRepo()
	require.NoError(t, settings.Set(ctx, SettingKeyRiskControlEnabled, "true"))
	require.NoError(t, settings.Set(ctx, SettingKeyContentModerationConfig, `{"ban_threshold":1}`))
	email := NewEmailService(riskAdminFailingSMTPSettings{settings}, nil)
	NewNotificationEmailService(settings, email)
	users := &contentModerationTestUserRepo{user: &User{ID: 42, Role: RoleUser, Status: StatusActive}}
	svc := &ContentModerationService{settingRepo: settings, repo: &contentModerationTestRepo{}, userRepo: users, emailService: email}
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var events []RiskAdminEvent
	svc.SetRiskAdminNotifier(func(event RiskAdminEvent) { events = append(events, event) })
	record := newContentModerationFlaggedLog(42)
	record.UserEmail = "synthetic-user@example.com"
	cfg := defaultContentModerationConfig()
	cfg.BanThreshold = 1
	svc.persistContentModerationLog(ctx, cfg, record, "", false, true)
	_, err := svc.UnbanUser(ctx, 42)
	require.NoError(t, err)
	svc.RecordCyberPolicyEvent(ctx, CyberPolicyRecordInput{UserID: 42, UserEmail: record.UserEmail, UpstreamMessage: "private-marker"})
	require.Len(t, events, 2)
	for _, name := range []string{"email_failed", "ban_email_failed", "cyber_email_failed", "cyber_ban_email_failed"} {
		require.Contains(t, output.String(), "content_moderation."+name)
	}
	require.NotContains(t, output.String(), "@example.com")
	require.NotContains(t, output.String(), "private-marker")
}

type riskAdminWriteRepo struct {
	contentModerationTestRepo
	id        int64
	createdAt time.Time
	err       error
}

func (repo *riskAdminWriteRepo) CreateLog(_ context.Context, record *ContentModerationLog) error {
	record.ID = repo.id
	if !repo.createdAt.IsZero() {
		record.CreatedAt = repo.createdAt
	}
	return repo.err
}

func TestRiskAdminEventRequiresSuccessfulInsertReturningIDAndTime(t *testing.T) {
	ctx := context.Background()
	for _, repo := range []*riskAdminWriteRepo{
		{id: 15, createdAt: time.Now(), err: errors.New("synthetic insert error")},
		{id: 0, createdAt: time.Now()},
		{id: -1, createdAt: time.Now()},
		{id: 15},
	} {
		svc := &ContentModerationService{
			repo: repo, settingRepo: &contentModerationTestSettingRepo{values: map[string]string{SettingKeyRiskControlEnabled: "true"}},
		}
		svc.SetRiskAdminNotifier(func(event RiskAdminEvent) { t.Fatalf("unexpected event %+v", event) })
		record := &ContentModerationLog{Action: ContentModerationActionBlock, Flagged: true}
		svc.persistContentModerationLog(ctx, defaultContentModerationConfig(), record, "", false, true)
		svc.RecordCyberPolicyEvent(ctx, CyberPolicyRecordInput{UserID: 42})
		svc.RecordImageSafetyEvent(ctx, ImageSafetyRecordInput{UserID: 42})
	}
}

func TestRiskAdminEventRejectsUnknownFieldsAndInvalidScores(t *testing.T) {
	svc := &ContentModerationService{}
	var events []RiskAdminEvent
	svc.SetRiskAdminNotifier(func(event RiskAdminEvent) { events = append(events, event) })
	for _, record := range []ContentModerationLog{
		{Action: ContentModerationActionAllow, Mode: ContentModerationModePreBlock, Flagged: true},
		{Action: ContentModerationActionBlock, Mode: ContentModerationModeRiskControlLogOnly, Flagged: true},
		{Action: ContentModerationActionCyberPolicy, Mode: ContentModerationModeCyberLogOnly, Flagged: true},
		{Action: ContentModerationActionBlock},
		{Action: ContentModerationActionError, Flagged: true},
		{Action: "private-marker", Flagged: true},
	} {
		record.ID, record.CreatedAt = 7, time.Now()
		svc.notifyRiskAdmin(&record, nil, true, false)
	}
	require.Empty(t, events)
	record := &ContentModerationLog{
		ID: 8, CreatedAt: time.Now(), Flagged: true, Action: ContentModerationActionBlock, HighestCategory: "private-marker",
		InputExcerpt: "private-marker", EncryptedInput: "private-marker", MatchedKeyword: "private-marker", Error: "private-marker",
	}
	for _, score := range []float64{0, -1, 1.1, math.NaN(), math.Inf(1)} {
		record.HighestScore = score
		svc.notifyRiskAdmin(record, nil, false, false)
	}
	require.Len(t, events, 5)
	for _, event := range events {
		require.Empty(t, event.Category)
		require.False(t, event.HasScore)
		require.NotContains(t, fmt.Sprintf("%+v", event), "private-marker")
		require.NotContains(t, event.TelegramText(false), "评分")
	}
	svc.SetRiskAdminNotifier(nil)
	svc.notifyRiskAdmin(record, nil, false, false)
	require.Len(t, events, 5)
}
