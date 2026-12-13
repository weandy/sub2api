package service

import (
	"context"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type notificationStoreRepo struct {
	SettingRepository
	rows map[string]Setting
	fail string
}

func (repo *notificationStoreRepo) Get(_ context.Context, key string) (*Setting, error) {
	if key == repo.fail {
		return nil, errors.New("private-db-marker")
	}
	row, found := repo.rows[key]
	if !found {
		return nil, ErrSettingNotFound
	}
	return &row, nil
}

type notificationTestEncryptor struct {
	fail bool
}

func (enc notificationTestEncryptor) Encrypt(value string) (string, error) {
	if enc.fail {
		return "", errors.New("private-encrypt-marker:" + value)
	}
	return base64.StdEncoding.EncodeToString([]byte(value)), nil
}

func (enc notificationTestEncryptor) Decrypt(value string) (string, error) {
	if enc.fail {
		return "", errors.New("private-decrypt-marker:" + value)
	}
	plain, err := base64.StdEncoding.DecodeString(value)
	return string(plain), err
}

type notificationStoredValue struct {
	raw string
}

func (capture *notificationStoredValue) Match(value driver.Value) bool {
	text, ok := value.(string)
	capture.raw = text
	return ok
}

type notificationStoreFixture struct {
	*AdminNotificationStore
	repo *notificationStoreRepo
	mock sqlmock.Sqlmock
	now  time.Time
}

func newNotificationStoreFixture(t *testing.T) *notificationStoreFixture {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() {
		defer func() { _ = db.Close() }()
		require.NoError(t, mock.ExpectationsWereMet())
	})
	repo := &notificationStoreRepo{rows: map[string]Setting{}}
	cfg := &config.Config{Totp: config.TotpConfig{EncryptionKeyConfigured: true}}
	return &notificationStoreFixture{
		AdminNotificationStore: NewAdminNotificationStore(db, repo, nil, notificationTestEncryptor{}, cfg),
		repo:                   repo,
		mock:                   mock,
		now:                    time.Date(2026, 3, 1, 1, 2, 3, 0, time.UTC),
	}
}

func (fixture *notificationStoreFixture) expectWrite(key string, reads ...string) {
	fixture.mock.ExpectBegin()
	fixture.mock.ExpectExec(`SELECT pg_advisory_xact_lock`).WithArgs(SettingKeyAdminNotificationChannels).
		WillReturnResult(sqlmock.NewResult(0, 1))
	for _, name := range append([]string{key}, reads...) {
		lock := "SHARE"
		if name == key {
			lock = "UPDATE"
		}
		rows := sqlmock.NewRows([]string{"value", "updated_at"})
		if row, exists := fixture.repo.rows[name]; exists {
			rows.AddRow(row.Value, row.UpdatedAt)
		}
		fixture.mock.ExpectQuery(`SELECT value, updated_at FROM settings WHERE key=\$1 FOR ` + lock).WithArgs(name).WillReturnRows(rows)
	}
}

func (fixture *notificationStoreFixture) expectUpsert(key string) *notificationStoredValue {
	capture := &notificationStoredValue{}
	fixture.mock.ExpectQuery(`SELECT clock_timestamp\(\)`).WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(fixture.now))
	fixture.mock.ExpectExec(`(?s)INSERT INTO settings .*ON CONFLICT \(key\) DO UPDATE`).
		WithArgs(key, capture, fixture.now).WillReturnResult(sqlmock.NewResult(0, 1))
	fixture.mock.ExpectCommit()
	return capture
}

func (fixture *notificationStoreFixture) saveChannels(t *testing.T, version int64, items ...NotificationChannelInput) NotificationChannelsView {
	t.Helper()
	reads := []string{SettingKeySMTPHost}
	if fixture.ops != nil {
		reads = append(reads, SettingKeyOpsMonitoringEnabled, SettingKeyOpsEmailNotificationConfig)
	}
	fixture.expectWrite(SettingKeyAdminNotificationChannels, reads...)
	capture := fixture.expectUpsert(SettingKeyAdminNotificationChannels)
	view, savedVersion, err := fixture.SaveChannels(context.Background(), version, NotificationChannelsInput{Channels: append([]NotificationChannelInput{}, items...)})
	require.NoError(t, err)
	require.Equal(t, version+1, savedVersion)
	fixture.repo.rows[SettingKeyAdminNotificationChannels] = Setting{Value: capture.raw, UpdatedAt: fixture.now}
	fixture.now = fixture.now.Add(time.Second)
	return view
}

func (fixture *notificationStoreFixture) saveSubscription(t *testing.T, version int64, input RiskNotificationSubscription, reads ...string) {
	t.Helper()
	fixture.expectWrite(SettingKeyRiskControlAdminNotifications, reads...)
	capture := fixture.expectUpsert(SettingKeyRiskControlAdminNotifications)
	saved, savedVersion, err := fixture.SaveSubscription(context.Background(), version, input)
	require.NoError(t, err)
	require.Equal(t, version+1, savedVersion)
	require.Equal(t, fixture.now, saved.UpdatedAt)
	fixture.repo.rows[SettingKeyRiskControlAdminNotifications] = Setting{Value: capture.raw, UpdatedAt: fixture.now}
	reloaded, readVersion, err := fixture.Subscription(context.Background())
	require.NoError(t, err)
	require.Equal(t, savedVersion, readVersion)
	require.Equal(t, saved, reloaded)
	fixture.now = fixture.now.Add(time.Second)
}

func TestAdminNotificationStoreReadOnlyDefaultsAndSafeErrors(t *testing.T) {
	ctx := context.Background()
	fixture := newNotificationStoreFixture(t)
	fixture.ops = &OpsService{settingRepo: fixture.repo}
	view, version, err := fixture.Channels(ctx)
	require.NoError(t, err)
	require.Zero(t, version)
	require.Equal(t, NotificationChannelsView{Channels: []NotificationChannelView{}, TokenStorageAvailable: true}, view)
	options, err := fixture.Options(ctx)
	require.NoError(t, err)
	require.Equal(t, []NotificationChannelOption{}, options)
	subscription, version, err := fixture.Subscription(ctx)
	require.NoError(t, err)
	require.Zero(t, version)
	require.False(t, subscription.Enabled)
	encoded, err := json.Marshal(subscription)
	require.NoError(t, err)
	require.JSONEq(t, `{"enabled":false,"channel_ids":[],"events":["engine","auto_ban"]}`, string(encoded))
	require.Empty(t, fixture.repo.rows)

	for _, key := range []string{SettingKeyAdminNotificationChannels, SettingKeyRiskControlAdminNotifications} {
		for _, invalid := range []string{"", "null", `{"version":1}`, "private-invalid-json", "read-failure"} {
			fixture.repo.rows[key] = Setting{Value: invalid, UpdatedAt: fixture.now}
			if invalid == "read-failure" {
				fixture.repo.fail = key
			}
			if key == SettingKeyAdminNotificationChannels {
				_, _, err = fixture.Channels(ctx)
			} else {
				_, _, err = fixture.Subscription(ctx)
			}
			require.ErrorIs(t, err, errNotificationStorage)
			require.NotContains(t, err.Error(), "private")
		}
	}
}

func TestAdminNotificationStoreVersionsCredentialsAndRedaction(t *testing.T) {
	ctx := context.Background()
	fixture := newNotificationStoreFixture(t)
	fixture.repo.rows[SettingKeySMTPHost] = Setting{Value: "smtp.example.invalid", UpdatedAt: fixture.now}
	email := NotificationChannelInput{
		Name: "Mailbox", Type: "email", Enabled: true, Source: "direct", Language: "en",
		Recipients: []string{" Alert@example.invalid ", "alert@example.invalid", "other@example.invalid"},
	}
	bot := NotificationChannelInput{Name: "Chat", Type: "telegram", ChatID: "-321", BotToken: "42:synthetic_marker"}
	first := fixture.saveChannels(t, 0, email, bot)
	email.ID, bot.ID = first.Channels[0].ID, first.Channels[1].ID
	require.NotEqual(t, email.ID, bot.ID)
	require.True(t, first.Channels[0].Available)
	require.Equal(t, []string{"alert@example.invalid", "other@example.invalid"}, first.Channels[0].Recipients)
	require.True(t, first.Channels[1].TokenConfigured)
	require.Equal(t, "disabled", first.Channels[1].Reason)
	stored := fixture.repo.rows[SettingKeyAdminNotificationChannels].Value
	require.NotContains(t, stored, bot.BotToken)
	require.NotContains(t, stored, `"bot_token"`)
	var saved storedNotificationChannels
	require.NoError(t, json.Unmarshal([]byte(stored), &saved))
	ciphertext := saved.Channels[1].TokenCiphertext
	require.NotEmpty(t, ciphertext)
	plain, err := fixture.encryptor.Decrypt(ciphertext)
	require.NoError(t, err)
	require.Equal(t, notificationTokenPrefix(bot.ID)+bot.BotToken, plain)

	view, version, err := fixture.Channels(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(1), version)
	require.Equal(t, first, view)
	public, err := json.Marshal(view)
	require.NoError(t, err)
	require.NotContains(t, string(public), ciphertext)
	require.NotContains(t, string(public), bot.BotToken)
	require.NotContains(t, string(public), "bot_token")
	options, err := fixture.Options(ctx)
	require.NoError(t, err)
	optionJSON, err := json.Marshal(options)
	require.NoError(t, err)
	require.JSONEq(t, fmt.Sprintf(`[{"id":%q,"name":"Mailbox","type":"email","available":true,"reason":""},
		{"id":%q,"name":"Chat","type":"telegram","available":false,"reason":"disabled"}]`, email.ID, bot.ID), string(optionJSON))

	before, err := fixture.Resolve(ctx, email.ID)
	require.NoError(t, err)
	require.Equal(t, "en", before.Language)
	test, err := fixture.Resolve(ctx, bot.ID)
	require.NoError(t, err)
	require.False(t, test.Enabled)
	require.Equal(t, bot.BotToken, test.BotToken)
	require.Equal(t, first.Channels[1].Version, test.Version)
	targetJSON, err := json.Marshal(test)
	require.NoError(t, err)
	require.JSONEq(t, `{}`, string(targetJSON))
	require.NotContains(t, fmt.Sprintf("%+v %#v", test, test), bot.BotToken)

	bot.BotToken, bot.Enabled = "", true
	second := fixture.saveChannels(t, 1, bot, email)
	after, err := fixture.Resolve(ctx, email.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Equal(t, before.Version, second.Channels[1].Version)
	require.Contains(t, fixture.repo.rows[SettingKeyAdminNotificationChannels].Value, ciphertext)
	reloaded, err := fixture.Resolve(ctx, bot.ID)
	require.NoError(t, err)
	require.Equal(t, test.BotToken, reloaded.BotToken)
	require.True(t, reloaded.Enabled)
	require.Greater(t, reloaded.Version, test.Version)
	require.True(t, reloaded.UpdatedAt.After(test.UpdatedAt))

	bot.BotToken = "43:synthetic_replacement"
	third := fixture.saveChannels(t, 2, email, bot)
	replaced, err := fixture.Resolve(ctx, bot.ID)
	require.NoError(t, err)
	require.Equal(t, bot.BotToken, replaced.BotToken)
	require.NotEqual(t, second.Channels[0].Version, third.Channels[1].Version)
	bot.Enabled, bot.ClearToken, bot.BotToken = false, true, ""
	cleared := fixture.saveChannels(t, 3, email, bot)
	require.False(t, cleared.Channels[1].TokenConfigured)
	_, err = fixture.Resolve(ctx, bot.ID)
	require.Equal(t, "not_configured", infraerrors.Reason(err))
	bot.ID, bot.ClearToken = "", false
	recreated := fixture.saveChannels(t, 4, email, bot)
	require.NotEqual(t, cleared.Channels[1].ID, recreated.Channels[1].ID)
	_, err = fixture.Resolve(ctx, cleared.Channels[1].ID)
	require.True(t, infraerrors.IsNotFound(err))
}

func TestAdminNotificationStoreOpsReferenceIsLiveAndPrivate(t *testing.T) {
	ctx := context.Background()
	fixture := newNotificationStoreFixture(t)
	fixture.ops = &OpsService{settingRepo: fixture.repo}
	fixture.repo.rows[SettingKeySMTPHost] = Setting{Value: "smtp.example.invalid", UpdatedAt: fixture.now}
	alert := func(alias string, when time.Time) Setting {
		return Setting{Value: fmt.Sprintf(`{"alert":{"enabled":true,"recipients":["%s@example.invalid"]},
			"report":{"enabled":true,"recipients":["report@example.invalid"]}}`, alias), UpdatedAt: when}
	}
	fixture.repo.rows[SettingKeyOpsEmailNotificationConfig] = alert("old", fixture.now)
	opsChannel := NotificationChannelInput{Name: "Ops", Type: "email", Enabled: true, Source: "ops"}
	email := NotificationChannelInput{Name: "Mail", Type: "email", Enabled: true, Recipients: []string{"direct@example.invalid"}}
	view := fixture.saveChannels(t, 0, opsChannel, email)
	require.True(t, view.OpsAvailable)
	require.Empty(t, view.Channels[0].Recipients)
	require.NotContains(t, fixture.repo.rows[SettingKeyAdminNotificationChannels].Value, "old@example.invalid")
	opsChannel.ID, email.ID = view.Channels[0].ID, view.Channels[1].ID
	old, err := fixture.Resolve(ctx, opsChannel.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"old@example.invalid"}, old.Recipients)
	require.Equal(t, view.Channels[0].Version, old.Version)
	require.Positive(t, old.Version)
	require.LessOrEqual(t, old.Version, int64(maxNotificationVersion))
	fixture.repo.rows[SettingKeyOpsEmailNotificationConfig] = alert("new", fixture.now)
	current, err := fixture.Resolve(ctx, opsChannel.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"new@example.invalid"}, current.Recipients)
	require.NotEqual(t, old.Version, current.Version)
	require.Equal(t, fixture.now, current.UpdatedAt)
	require.True(t, current.UpdatedAt.After(old.UpdatedAt))
	changed, version, err := fixture.Channels(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(1), version)
	require.Equal(t, current.Version, changed.Channels[0].Version)
	require.Equal(t, view.Channels[1], changed.Channels[1])
	public, err := json.Marshal(changed)
	require.NoError(t, err)
	require.NotContains(t, string(public), "new@example.invalid")
	require.NotContains(t, string(public), "report@example.invalid")
	fixture.repo.rows[SettingKeyOpsEmailNotificationConfig] = alert("same-time", fixture.now)
	sameTime, err := fixture.Resolve(ctx, opsChannel.ID)
	require.NoError(t, err)
	require.NotEqual(t, current.Version, sameTime.Version)

	restricted := adminaccess.WithPrincipal(ctx, &adminaccess.Principal{Policy: adminaccess.Policy{FullAccess: true}})
	_, err = fixture.Resolve(restricted, opsChannel.ID)
	require.Equal(t, "ops_unavailable", infraerrors.Reason(err))
	fixture.ops.SetMonitoringEnabled(false)
	_, err = fixture.Resolve(ctx, opsChannel.ID)
	require.Equal(t, "ops_unavailable", infraerrors.Reason(err))
	fixture.ops.SetMonitoringEnabled(true)
	fixture.repo.rows[SettingKeyOpsMonitoringEnabled] = Setting{Value: "false", UpdatedAt: fixture.now}
	_, err = fixture.Resolve(ctx, opsChannel.ID)
	require.Equal(t, "ops_unavailable", infraerrors.Reason(err))
	delete(fixture.repo.rows, SettingKeyOpsMonitoringEnabled)
	for _, check := range []struct {
		raw    string
		reason string
	}{
		{`{"alert":{"enabled":true,"recipients":[]}}`, "ops_empty"},
		{`{"alert":{"enabled":false,"recipients":["old@example.invalid"]}}`, "ops_unavailable"},
		{`{"alert":{"enabled":true,"recipients":["invalid"]}}`, "ops_unavailable"},
		{"invalid-json", "ops_unavailable"},
	} {
		fixture.repo.rows[SettingKeyOpsEmailNotificationConfig] = Setting{Value: check.raw, UpdatedAt: fixture.now}
		_, err = fixture.Resolve(ctx, opsChannel.ID)
		require.Equal(t, check.reason, infraerrors.Reason(err))
	}
	fixture.repo.fail = SettingKeyOpsEmailNotificationConfig
	options, err := fixture.Options(ctx)
	require.NoError(t, err)
	require.Equal(t, "ops_unavailable", options[0].Reason)
	require.True(t, options[1].Available)
	direct, err := fixture.Resolve(ctx, email.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"direct@example.invalid"}, direct.Recipients)
}

func TestAdminNotificationStoreRejectsUnauthorizedAndMissingOpsBinding(t *testing.T) {
	ctx := context.Background()
	fixture := newNotificationStoreFixture(t)
	fixture.ops = &OpsService{settingRepo: fixture.repo}
	input := NotificationChannelsInput{Channels: []NotificationChannelInput{
		{Type: "email", Source: "ops", Name: "Ops", Enabled: true},
	}}
	fixture.expectWrite(SettingKeyAdminNotificationChannels, SettingKeySMTPHost, SettingKeyOpsMonitoringEnabled, SettingKeyOpsEmailNotificationConfig)
	fixture.mock.ExpectRollback()
	_, _, err := fixture.SaveChannels(ctx, 0, input)
	require.ErrorIs(t, err, errNotificationOps)
	require.Empty(t, fixture.repo.rows)
	fixture.repo.rows[SettingKeyOpsEmailNotificationConfig] = Setting{
		Value: `{"alert":{"enabled":true,"recipients":["duty@example.invalid"]}}`, UpdatedAt: fixture.now,
	}
	restricted := adminaccess.WithPrincipal(ctx, &adminaccess.Principal{})
	fixture.expectWrite(SettingKeyAdminNotificationChannels, SettingKeySMTPHost)
	fixture.mock.ExpectRollback()
	_, _, err = fixture.SaveChannels(restricted, 0, input)
	require.ErrorIs(t, err, errNotificationOps)
	fixture.ops.SetMonitoringEnabled(false)
	fixture.expectWrite(SettingKeyAdminNotificationChannels, SettingKeySMTPHost)
	fixture.mock.ExpectRollback()
	_, _, err = fixture.SaveChannels(ctx, 0, input)
	require.ErrorIs(t, err, errNotificationOps)
}

func TestAdminNotificationStoreEmailOnlyWithEphemeralKey(t *testing.T) {
	fixture := newNotificationStoreFixture(t)
	fixture.AdminNotificationStore = NewAdminNotificationStore(fixture.db, fixture.repo, nil, notificationTestEncryptor{}, &config.Config{})
	fixture.repo.rows[SettingKeySMTPHost] = Setting{Value: "smtp.example.invalid", UpdatedAt: fixture.now}
	email := NotificationChannelInput{Name: "Mail", Type: "email", Enabled: true, Recipients: []string{"admin@example.invalid"}}
	view := fixture.saveChannels(t, 0, email)
	require.True(t, view.Channels[0].Available)
	require.False(t, view.TokenStorageAvailable)
	fixture.expectWrite(SettingKeyAdminNotificationChannels, SettingKeySMTPHost)
	fixture.mock.ExpectRollback()
	_, _, err := fixture.SaveChannels(context.Background(), 1, NotificationChannelsInput{Channels: []NotificationChannelInput{
		{Type: "telegram", Name: "Chat", ChatID: "-23", BotToken: "42:synthetic"},
	}})
	require.ErrorIs(t, err, errNotificationToken)
}

func TestAdminNotificationStoreSubscriptionSelectionAndConflicts(t *testing.T) {
	ctx := context.Background()
	fixture := newNotificationStoreFixture(t)
	fixture.repo.rows[SettingKeySMTPHost] = Setting{Value: "smtp.example.invalid", UpdatedAt: fixture.now}
	first := NotificationChannelInput{Name: "Primary", Type: "email", Enabled: true, Recipients: []string{"one@example.invalid"}}
	second := NotificationChannelInput{Name: "Backup", Type: "email", Enabled: true, Recipients: []string{"two@example.invalid"}}
	view := fixture.saveChannels(t, 0, first, second)
	first.ID, second.ID = view.Channels[0].ID, view.Channels[1].ID
	selection := RiskNotificationSubscription{
		Enabled: true, ChannelIDs: []string{first.ID, second.ID},
		Events:    []string{"engine", "keyword", "hash", "cyber_policy", "image_safety", "auto_ban"},
		UpdatedAt: fixture.now.Add(24 * time.Hour),
	}
	reads := []string{SettingKeyAdminNotificationChannels, SettingKeySMTPHost}
	fixture.saveSubscription(t, 0, selection, reads...)
	raw := fixture.repo.rows[SettingKeyRiskControlAdminNotifications].Value
	require.NotContains(t, raw, "example.invalid")
	require.NotContains(t, raw, "updated_at")
	require.NotContains(t, raw, "Primary")

	fixture.expectWrite(SettingKeyAdminNotificationChannels)
	fixture.mock.ExpectRollback()
	_, _, err := fixture.SaveChannels(ctx, 0, NotificationChannelsInput{Channels: []NotificationChannelInput{}})
	require.True(t, infraerrors.IsConflict(err))
	fixture.expectWrite(SettingKeyRiskControlAdminNotifications)
	fixture.mock.ExpectRollback()
	_, _, err = fixture.SaveSubscription(ctx, 0, selection)
	require.True(t, infraerrors.IsConflict(err))

	first.Enabled = false
	fixture.saveChannels(t, 1, first, second)
	fixture.saveSubscription(t, 1, selection, reads...)
	selection.ChannelIDs = []string{second.ID}
	fixture.saveSubscription(t, 2, selection, reads...)
	selection.ChannelIDs = []string{first.ID, second.ID}
	fixture.expectWrite(SettingKeyRiskControlAdminNotifications, reads...)
	fixture.mock.ExpectRollback()
	_, _, err = fixture.SaveSubscription(ctx, 3, selection)
	require.ErrorIs(t, err, errNotificationTarget)

	second.Enabled = false
	fixture.saveChannels(t, 2, second)
	selection.ChannelIDs = []string{second.ID}
	fixture.expectWrite(SettingKeyRiskControlAdminNotifications, reads...)
	fixture.mock.ExpectRollback()
	_, _, err = fixture.SaveSubscription(ctx, 3, selection)
	require.ErrorIs(t, err, errNotificationTarget)
	fixture.saveChannels(t, 3)
	selection.Enabled = false
	fixture.saveSubscription(t, 3, selection)
	selection.ChannelIDs = []string{first.ID}
	fixture.expectWrite(SettingKeyRiskControlAdminNotifications, SettingKeyAdminNotificationChannels)
	fixture.mock.ExpectRollback()
	_, _, err = fixture.SaveSubscription(ctx, 4, selection)
	require.ErrorIs(t, err, errNotificationTarget)
}

func TestAdminNotificationStoreDeletedChannelDoesNotBlockOtherSubscriptions(t *testing.T) {
	fixture := newNotificationStoreFixture(t)
	fixture.repo.rows[SettingKeySMTPHost] = Setting{Value: "smtp.example.invalid", UpdatedAt: fixture.now}
	primary := NotificationChannelInput{Name: "Primary", Type: "email", Enabled: true, Recipients: []string{"one@example.invalid"}}
	backup := NotificationChannelInput{Name: "Backup", Type: "email", Enabled: true, Recipients: []string{"two@example.invalid"}}
	original := fixture.saveChannels(t, 0, primary, backup)
	primary.ID = original.Channels[0].ID
	deleted := original.Channels[1].ID
	sub := RiskNotificationSubscription{Enabled: true, ChannelIDs: []string{primary.ID, deleted}, Events: []string{"engine"}}
	reads := []string{SettingKeyAdminNotificationChannels, SettingKeySMTPHost}
	fixture.saveSubscription(t, 0, sub, reads...)
	replacement := fixture.saveChannels(t, 1, primary, backup)
	require.NotEqual(t, deleted, replacement.Channels[1].ID)
	sub.Events = []string{"keyword"}
	fixture.saveSubscription(t, 1, sub, reads...)
	routes, err := fixture.routes(context.Background(), sub.ChannelIDs)
	require.NoError(t, err)
	require.Equal(t, []notificationRoute{{primary.ID, "email", 1}}, routes)
	sub.ChannelIDs = []string{primary.ID}
	fixture.saveSubscription(t, 2, sub, reads...)
	sub.ChannelIDs = append(sub.ChannelIDs, deleted)
	fixture.expectWrite(SettingKeyRiskControlAdminNotifications, SettingKeyAdminNotificationChannels)
	fixture.mock.ExpectRollback()
	_, _, err = fixture.SaveSubscription(context.Background(), 3, sub)
	require.ErrorIs(t, err, errNotificationTarget)
}

func TestAdminNotificationStoreCredentialFailuresAreIsolated(t *testing.T) {
	ctx := context.Background()
	fixture := newNotificationStoreFixture(t)
	fixture.repo.rows[SettingKeySMTPHost] = Setting{Value: "smtp.example.invalid", UpdatedAt: fixture.now}
	email := NotificationChannelInput{Name: "Mail", Type: "email", Enabled: true, Recipients: []string{"admin@example.invalid"}}
	bot := NotificationChannelInput{Name: "Group", Type: "telegram", Enabled: true, ChatID: "-21", BotToken: "11:synthetic_marker"}
	initial := fixture.saveChannels(t, 0, email, bot)
	email.ID, bot.ID = initial.Channels[0].ID, initial.Channels[1].ID
	fixture.encryptor = notificationTestEncryptor{fail: true}
	options, err := fixture.Options(ctx)
	require.NoError(t, err)
	require.True(t, options[0].Available)
	require.Equal(t, "credential_unavailable", options[1].Reason)
	target, err := fixture.Resolve(ctx, bot.ID)
	require.Empty(t, target.BotToken)
	require.Equal(t, "credential_unavailable", infraerrors.Reason(err))
	require.NotContains(t, err.Error(), "private-decrypt-marker")

	for _, fixedKey := range []bool{true, false} {
		fixture.tokenStorage = fixedKey
		fixture.expectWrite(SettingKeyAdminNotificationChannels, SettingKeySMTPHost)
		fixture.mock.ExpectRollback()
		_, _, err = fixture.SaveChannels(ctx, 1, NotificationChannelsInput{Channels: []NotificationChannelInput{email, bot}})
		require.ErrorIs(t, err, errNotificationToken)
		require.NotContains(t, err.Error(), "private-encrypt-marker")
		require.NotContains(t, err.Error(), bot.BotToken)
	}
	bot.BotToken = ""
	email.Recipients = []string{"replacement@example.invalid"}
	next := fixture.saveChannels(t, 1, email, bot)
	require.True(t, next.Channels[0].Available)
	require.False(t, next.TokenStorageAvailable)
	require.Equal(t, "credential_unavailable", next.Channels[1].Reason)
	require.Equal(t, initial.Channels[1].Version, next.Channels[1].Version)
	target, err = fixture.Resolve(ctx, email.ID)
	require.NoError(t, err)
	require.Greater(t, target.Version, initial.Channels[0].Version)
	require.Equal(t, email.Recipients, target.Recipients)
	delete(fixture.repo.rows, SettingKeySMTPHost)
	fixture.AdminNotificationStore = NewAdminNotificationStore(fixture.db, fixture.repo, nil, notificationTestEncryptor{}, &config.Config{
		Totp: config.TotpConfig{EncryptionKeyConfigured: true},
	})
	options, err = fixture.Options(ctx)
	require.NoError(t, err)
	require.Equal(t, "smtp_not_configured", options[0].Reason)
	require.True(t, options[1].Available)
	require.True(t, next.Channels[1].TokenConfigured)
}

func TestAdminNotificationStoreRejectsUnknownFieldsAndInvalidInput(t *testing.T) {
	var channels NotificationChannelsInput
	for _, raw := range []string{
		`{}`, `{"channels":null}`, `{"channels":[],"version":1}`,
		`{"channels":[{"name":"x","type":"telegram","enabled":true,"token_ciphertext":"private"}]}`,
		`{"channels":[{"name":"x","type":"email","enabled":false,"available":true}]}`,
		`{"channels":[{"name":"x","type":"email"}]}`,
	} {
		require.Error(t, json.Unmarshal([]byte(raw), &channels))
	}
	require.NoError(t, json.Unmarshal([]byte(`{"channels":[{"name":"Chat","type":"telegram","enabled":false,"chat_id":"-11","bot_token":"11:synthetic"}]}`), &channels))
	require.Equal(t, "11:synthetic", channels.Channels[0].BotToken)
	var input RiskNotificationSubscription
	for _, raw := range []string{
		`{}`, `{"enabled":false,"channel_ids":[],"events":[],"recipients":[]}`,
		`{"enabled":false,"channel_ids":[],"events":[],"updated_at":"private"}`,
		`{"enabled":false,"channel_ids":null,"events":[]}`, `{"channel_ids":[],"events":[]}`,
	} {
		require.Error(t, json.Unmarshal([]byte(raw), &input))
	}
	require.NoError(t, json.Unmarshal([]byte(`{"enabled":false,"channel_ids":[],"events":[]}`), &input))
	id := "ch_" + strings.Repeat("a", 32)
	for _, invalid := range []RiskNotificationSubscription{
		{Enabled: true, Events: []string{"keyword"}},
		{Enabled: true, ChannelIDs: []string{id}},
		{ChannelIDs: []string{"person@example.invalid"}},
		{ChannelIDs: []string{id, id}},
		{Events: []string{"cyber_log_only"}},
		{Events: []string{"engine", "engine"}},
	} {
		require.True(t, infraerrors.IsBadRequest(validateNotificationSubscription(invalid)))
	}
	fixture := newNotificationStoreFixture(t)
	for _, invalid := range []NotificationChannelInput{
		{ID: id, Name: "Unknown", Type: "email"},
		{Name: "Unsupported", Type: "webhook"},
		{Name: "person@example.invalid", Type: "email"},
		{Name: "11:synthetic", Type: "telegram"},
		{Name: "-201", Type: "telegram", ChatID: "-201"},
		{Name: "Mail", Type: "email", Language: "fr"},
		{Name: "Mail", Type: "email", Source: "ops"},
		{Name: "Mail", Type: "email", Source: "ops", Recipients: []string{"one@example.invalid"}},
		{Name: "Mail", Type: "email", Source: "report"},
		{Name: "Mail", Type: "email", Enabled: true},
		{Name: "Mail", Type: "email", BotToken: "11:synthetic"},
		{Name: "Mail", Type: "email", Recipients: []string{"one@example.invalid\r\n"}},
		{Name: "Mail", Type: "email", Recipients: []string{"one@example.invalid", "bad"}},
		{Name: "Mail", Type: "email", Recipients: []string{"me <one@example.invalid>"}},
		{Name: "Mail", Type: "email", Recipients: []string{"one@example.invalid, two@example.invalid"}},
		{Name: "Chat", Type: "telegram", ChatID: "https://example.invalid"},
		{Name: "Chat", Type: "telegram", ChatID: "@username"},
		{Name: "Chat", Type: "telegram", ChatID: "0"},
		{Name: "Chat", Type: "telegram", ChatID: "-123\n"},
		{Name: "Chat", Type: "telegram", Source: "ops"},
		{Name: "Chat", Type: "telegram", BotToken: "11:synthetic?query"},
		{Name: "Chat", Type: "telegram", BotToken: "11:synthetic", ClearToken: true},
		{Name: "Chat", Type: "telegram", Enabled: true, ClearToken: true},
	} {
		_, err := fixture.buildChannels(nil, []NotificationChannelInput{invalid}, notificationEmailSources{opsReason: "ops_unavailable"})
		require.True(t, infraerrors.IsBadRequest(err))
	}
	original := storedNotificationChannel{ID: id, Type: "email", Name: "Mail", Version: 1, UpdatedAt: fixture.now}
	duplicate := NotificationChannelInput{ID: id, Type: "email", Name: "Mail"}
	_, err := fixture.buildChannels([]storedNotificationChannel{original}, []NotificationChannelInput{duplicate, duplicate}, notificationEmailSources{})
	require.ErrorIs(t, err, errNotificationChannel)
}

func TestAdminNotificationStoreSaveFailureReturnsNoNewState(t *testing.T) {
	fixture := newNotificationStoreFixture(t)
	fixture.expectWrite(SettingKeyAdminNotificationChannels, SettingKeySMTPHost)
	fixture.mock.ExpectQuery(`SELECT clock_timestamp\(\)`).WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(fixture.now))
	fixture.mock.ExpectExec(`INSERT INTO settings`).WillReturnResult(sqlmock.NewResult(0, 1))
	fixture.mock.ExpectCommit().WillReturnError(errors.New("private-commit-marker"))
	view, version, err := fixture.SaveChannels(context.Background(), 0, NotificationChannelsInput{Channels: []NotificationChannelInput{}})
	require.ErrorIs(t, err, errNotificationStorage)
	require.NotContains(t, err.Error(), "private-commit-marker")
	require.Zero(t, version)
	require.Empty(t, view)
}

func TestAdminNotificationStoreMalformedChannelCannotRedirectOtherTargets(t *testing.T) {
	ctx := context.Background()
	fixture := newNotificationStoreFixture(t)
	fixture.repo.rows[SettingKeySMTPHost] = Setting{Value: "smtp.example.invalid", UpdatedAt: fixture.now}
	mail := NotificationChannelInput{Name: "Mail", Type: "email", Enabled: true, Recipients: []string{"receiver@example.invalid"}}
	bot := NotificationChannelInput{Name: "Chat", Type: "telegram", Enabled: true, ChatID: "-241", BotToken: "42:synthetic"}
	view := fixture.saveChannels(t, 0, mail, bot)
	row := fixture.repo.rows[SettingKeyAdminNotificationChannels]
	var saved storedNotificationChannels
	require.NoError(t, json.Unmarshal([]byte(row.Value), &saved))
	wrong := saved.Channels[1]
	wrong.ID = "ch_" + strings.Repeat("b", 32)
	_, ok := fixture.botToken(wrong)
	require.False(t, ok)
	saved.Channels = append(saved.Channels, saved.Channels[1])
	raw, err := json.Marshal(saved)
	require.NoError(t, err)
	fixture.repo.rows[SettingKeyAdminNotificationChannels] = Setting{Value: string(raw), UpdatedAt: fixture.now}
	_, err = fixture.Resolve(ctx, view.Channels[1].ID)
	require.True(t, infraerrors.IsNotFound(err))
	target, err := fixture.Resolve(ctx, view.Channels[0].ID)
	require.NoError(t, err)
	require.Equal(t, mail.Recipients, target.Recipients)
	routes, err := fixture.routes(ctx, []string{view.Channels[0].ID, view.Channels[1].ID})
	require.NoError(t, err)
	require.Equal(t, []notificationRoute{{target.ID, "email", target.Version}}, routes)
	options, err := fixture.Options(ctx)
	require.NoError(t, err)
	require.Len(t, options, 1)
	require.Equal(t, target.ID, options[0].ID)
	_, _, err = fixture.Channels(ctx)
	require.ErrorIs(t, err, errNotificationStorage)
	fixture.expectWrite(SettingKeyAdminNotificationChannels)
	fixture.mock.ExpectRollback()
	_, _, err = fixture.SaveChannels(ctx, 1, NotificationChannelsInput{Channels: []NotificationChannelInput{}})
	require.ErrorIs(t, err, errNotificationStorage)
}
