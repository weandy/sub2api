package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	SettingKeyAdminNotificationChannels     = "admin_notification_channels"
	SettingKeyRiskControlAdminNotifications = "risk_control_admin_notifications"
	maxNotificationVersion                  = 1<<53 - 1
)

var (
	errNotificationStorage = infraerrors.ServiceUnavailable("notification_storage_unavailable", "通知配置暂不可用")
	errNotificationVersion = infraerrors.Conflict("notification_version_conflict", "通知配置已更新，请刷新后重试")
	errNotificationInput   = infraerrors.BadRequest("notification_invalid_input", "通知配置格式不正确")
	errNotificationChannel = infraerrors.BadRequest("notification_invalid_channel", "通知渠道配置不正确")
	errNotificationTarget  = infraerrors.BadRequest("notification_channel_unavailable", "请选择可用的通知渠道")
	errNotificationEvents  = infraerrors.BadRequest("notification_invalid_events", "请选择有效且不重复的通知事件")
)

type AdminNotificationStore struct {
	db           *sql.DB
	settings     SettingRepository
	ops          *OpsService
	encryptor    SecretEncryptor
	tokenStorage bool
}

func NewAdminNotificationStore(db *sql.DB, settings SettingRepository, ops *OpsService, enc SecretEncryptor, cfg *config.Config) *AdminNotificationStore {
	return &AdminNotificationStore{
		db: db, settings: settings, ops: ops, encryptor: enc,
		tokenStorage: enc != nil && cfg != nil && cfg.Totp.EncryptionKeyConfigured,
	}
}

type RiskNotificationSubscription struct {
	Enabled    bool      `json:"enabled"`
	ChannelIDs []string  `json:"channel_ids"`
	Events     []string  `json:"events"`
	UpdatedAt  time.Time `json:"-"`
}

func (input *RiskNotificationSubscription) UnmarshalJSON(data []byte) error {
	var fields struct {
		Enabled    *bool    `json:"enabled"`
		ChannelIDs []string `json:"channel_ids"`
		Events     []string `json:"events"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&fields) != nil || fields.Enabled == nil || fields.ChannelIDs == nil || fields.Events == nil {
		return errNotificationInput
	}
	*input = RiskNotificationSubscription{Enabled: *fields.Enabled, ChannelIDs: fields.ChannelIDs, Events: fields.Events}
	return nil
}

type storedNotificationSubscription struct {
	Version      int64                        `json:"version"`
	Subscription RiskNotificationSubscription `json:"subscription"`
}

type storedNotificationChannels struct {
	Version    int64                       `json:"version"`
	Channels   []storedNotificationChannel `json:"channels"`
	incomplete bool
}

type notificationUpdate interface {
	stamp(time.Time)
}

func (next *storedNotificationSubscription) stamp(now time.Time) {
	next.Subscription.UpdatedAt = now
}

func (next *storedNotificationChannels) stamp(now time.Time) {
	for index := range next.Channels {
		if next.Channels[index].UpdatedAt.IsZero() {
			next.Channels[index].UpdatedAt = now
		}
	}
}

type notificationRead func(key string) (*Setting, error)

func (store *AdminNotificationStore) reader(ctx context.Context) notificationRead {
	return func(key string) (*Setting, error) {
		if store == nil || store.settings == nil {
			return nil, errNotificationStorage
		}
		return store.settings.Get(ctx, key)
	}
}

func (read notificationRead) channels() (storedNotificationChannels, error) {
	row, err := read(SettingKeyAdminNotificationChannels)
	if errors.Is(err, ErrSettingNotFound) {
		return storedNotificationChannels{Channels: []storedNotificationChannel{}}, nil
	}
	var envelope struct {
		Version  int64             `json:"version"`
		Channels []json.RawMessage `json:"channels"`
	}
	if err != nil || row == nil || json.Unmarshal([]byte(row.Value), &envelope) != nil ||
		envelope.Version < 1 || envelope.Version > maxNotificationVersion || envelope.Channels == nil {
		return storedNotificationChannels{}, errNotificationStorage
	}
	saved := storedNotificationChannels{Version: envelope.Version, Channels: make([]storedNotificationChannel, 0, len(envelope.Channels))}
	counts := make(map[string]int, len(envelope.Channels))
	for _, raw := range envelope.Channels {
		var channel storedNotificationChannel
		decodeErr := json.Unmarshal(raw, &channel)
		counts[channel.ID]++
		if decodeErr != nil || !ValidNotificationChannelID(channel.ID) || !validNotificationName(channel.Name) ||
			channel.Version < 1 || channel.Version > saved.Version || channel.UpdatedAt.IsZero() ||
			(channel.Type != "email" && channel.Type != "telegram") {
			continue
		}
		saved.Channels = append(saved.Channels, channel)
	}
	saved.Channels = slices.DeleteFunc(saved.Channels, func(channel storedNotificationChannel) bool {
		return counts[channel.ID] != 1
	})
	saved.incomplete = len(saved.Channels) != len(envelope.Channels)
	return saved, nil
}

func (read notificationRead) subscription() (storedNotificationSubscription, error) {
	row, err := read(SettingKeyRiskControlAdminNotifications)
	if errors.Is(err, ErrSettingNotFound) {
		return storedNotificationSubscription{Subscription: RiskNotificationSubscription{
			ChannelIDs: []string{}, Events: []string{"engine", "auto_ban"},
		}}, nil
	}
	var saved storedNotificationSubscription
	if err != nil || row == nil || row.UpdatedAt.IsZero() || json.Unmarshal([]byte(row.Value), &saved) != nil ||
		saved.Version < 1 || saved.Version > maxNotificationVersion || saved.Subscription.ChannelIDs == nil ||
		validateNotificationSubscription(saved.Subscription) != nil {
		return storedNotificationSubscription{}, errNotificationStorage
	}
	saved.Subscription.UpdatedAt = row.UpdatedAt
	return saved, nil
}

func (store *AdminNotificationStore) save(ctx context.Context, key string, expectedVersion int64, build func(notificationRead) (notificationUpdate, error)) error {
	if store == nil || store.db == nil {
		return errNotificationStorage
	}
	if expectedVersion < 0 || expectedVersion >= maxNotificationVersion {
		return errNotificationInput
	}
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return errNotificationStorage
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, SettingKeyAdminNotificationChannels); err != nil {
		return errNotificationStorage
	}
	read := func(name string) (*Setting, error) {
		row := &Setting{Key: name}
		query := `SELECT value, updated_at FROM settings WHERE key=$1 FOR SHARE`
		if name == key {
			query = `SELECT value, updated_at FROM settings WHERE key=$1 FOR UPDATE`
		}
		err := tx.QueryRowContext(ctx, query, name).Scan(&row.Value, &row.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrSettingNotFound
		}
		if err != nil {
			return nil, errNotificationStorage
		}
		return row, nil
	}
	next, err := build(read)
	if err != nil {
		return err
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil || now.IsZero() {
		return errNotificationStorage
	}
	next.stamp(now.UTC())
	raw, err := json.Marshal(next)
	if err != nil {
		return errNotificationStorage
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, $3)
		ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=EXCLUDED.updated_at`,
		key, string(raw), now); err != nil {
		return errNotificationStorage
	}
	if err := tx.Commit(); err != nil {
		return errNotificationStorage
	}
	return nil
}

func (store *AdminNotificationStore) Channels(ctx context.Context) (NotificationChannelsView, int64, error) {
	read := store.reader(ctx)
	saved, err := read.channels()
	if err != nil || saved.incomplete {
		return NotificationChannelsView{}, 0, errNotificationStorage
	}
	return store.channelView(saved.Channels, store.emailSources(ctx, read, true)), saved.Version, nil
}

func (store *AdminNotificationStore) Options(ctx context.Context) ([]NotificationChannelOption, error) {
	read := store.reader(ctx)
	saved, err := read.channels()
	if err != nil {
		return nil, err
	}
	sources := store.emailSources(ctx, read, true)
	options := make([]NotificationChannelOption, 0, len(saved.Channels))
	for _, channel := range saved.Channels {
		_, reason := store.status(channel, sources)
		options = append(options, NotificationChannelOption{
			ID: channel.ID, Name: channel.Name, Type: channel.Type, Available: reason == "", Reason: reason,
		})
	}
	return options, nil
}

func (store *AdminNotificationStore) SaveChannels(ctx context.Context, expectedVersion int64, input NotificationChannelsInput) (NotificationChannelsView, int64, error) {
	if input.Channels == nil {
		return NotificationChannelsView{}, 0, errNotificationInput
	}
	next := storedNotificationChannels{Version: expectedVersion + 1}
	var sources notificationEmailSources
	err := store.save(ctx, SettingKeyAdminNotificationChannels, expectedVersion, func(read notificationRead) (notificationUpdate, error) {
		current, err := read.channels()
		if err != nil || current.incomplete {
			return nil, errNotificationStorage
		}
		if current.Version != expectedVersion {
			return nil, errNotificationVersion
		}
		sources = store.emailSources(ctx, read, true)
		next.Channels, err = store.buildChannels(current.Channels, input.Channels, sources)
		return &next, err
	})
	if err != nil {
		return NotificationChannelsView{}, 0, err
	}
	return store.channelView(next.Channels, sources), next.Version, nil
}

func (store *AdminNotificationStore) Subscription(ctx context.Context) (RiskNotificationSubscription, int64, error) {
	saved, err := store.reader(ctx).subscription()
	return saved.Subscription, saved.Version, err
}

func (store *AdminNotificationStore) SaveSubscription(ctx context.Context, expectedVersion int64, input RiskNotificationSubscription) (RiskNotificationSubscription, int64, error) {
	if err := validateNotificationSubscription(input); err != nil {
		return RiskNotificationSubscription{}, 0, err
	}
	input.ChannelIDs = append([]string{}, input.ChannelIDs...)
	input.Events = append([]string{}, input.Events...)
	next := storedNotificationSubscription{Version: expectedVersion + 1, Subscription: input}
	err := store.save(ctx, SettingKeyRiskControlAdminNotifications, expectedVersion, func(read notificationRead) (notificationUpdate, error) {
		current, err := read.subscription()
		if err != nil {
			return nil, err
		}
		if current.Version != expectedVersion {
			return nil, errNotificationVersion
		}
		if err := store.checkSelection(ctx, read, current.Subscription, input); err != nil {
			return nil, err
		}
		return &next, nil
	})
	if err != nil {
		return RiskNotificationSubscription{}, 0, err
	}
	return next.Subscription, next.Version, nil
}

func validateNotificationSubscription(input RiskNotificationSubscription) error {
	if input.Enabled && len(input.ChannelIDs) == 0 {
		return errNotificationTarget
	}
	seen := make(map[string]bool, len(input.ChannelIDs))
	for _, id := range input.ChannelIDs {
		if !ValidNotificationChannelID(id) || seen[id] {
			return errNotificationTarget
		}
		seen[id] = true
	}
	if input.Enabled && len(input.Events) == 0 {
		return errNotificationEvents
	}
	for index, event := range input.Events {
		switch event {
		case "engine", "keyword", "hash", "cyber_policy", "image_safety", "auto_ban":
			if slices.Contains(input.Events[:index], event) {
				return errNotificationEvents
			}
		default:
			return errNotificationEvents
		}
	}
	return nil
}

func (store *AdminNotificationStore) checkSelection(ctx context.Context, read notificationRead, previous, input RiskNotificationSubscription) error {
	previousIDs := make(map[string]bool, len(previous.ChannelIDs))
	for _, id := range previous.ChannelIDs {
		previousIDs[id] = true
	}
	needsCheck := input.Enabled
	pending := make(map[string]bool, len(input.ChannelIDs))
	for _, id := range input.ChannelIDs {
		pending[id] = true
		needsCheck = needsCheck || !previousIDs[id]
	}
	if !needsCheck {
		return nil
	}
	saved, err := read.channels()
	if err != nil {
		return err
	}
	selected := make([]storedNotificationChannel, 0, len(input.ChannelIDs))
	needsEmail, needsOps := false, false
	for _, channel := range saved.Channels {
		if pending[channel.ID] {
			delete(pending, channel.ID)
			selected = append(selected, channel)
			needsEmail = needsEmail || channel.Type == "email"
			needsOps = needsOps || channel.Source == "ops"
		}
	}
	// Retain stale IDs already on this subscription until explicitly removed.
	// A replacement channel always receives a new ID and requires a new opt-in.
	for id := range pending {
		if !previousIDs[id] {
			return errNotificationTarget
		}
	}
	var sources notificationEmailSources
	if needsEmail {
		sources = store.emailSources(ctx, read, needsOps)
	}
	active := false
	for _, channel := range selected {
		_, reason := store.status(channel, sources)
		if reason != "" && !previousIDs[channel.ID] {
			return errNotificationTarget
		}
		active = active || reason == ""
	}
	if input.Enabled && !active {
		return errNotificationTarget
	}
	return nil
}

type notificationRoute struct {
	ID, Type string
	Version  int64
}

// Read only routing metadata. Decryption belongs to the selected channel's
// worker. An unusable channel must not prevent dispatch to the others.
func (store *AdminNotificationStore) routes(ctx context.Context, ids []string) ([]notificationRoute, error) {
	read := store.reader(ctx)
	saved, err := read.channels()
	if err != nil {
		return nil, err
	}
	routes := make([]notificationRoute, 0, len(ids))
	var ops *notificationEmailSources
	for _, ch := range saved.Channels {
		if !ch.Enabled || !slices.Contains(ids, ch.ID) {
			continue
		}
		version := ch.Version
		if ch.Source == "ops" {
			if ops == nil {
				sources := store.emailSources(ctx, read, true)
				ops = &sources
			}
			if ops.opsReason != "" {
				continue
			}
			version = ops.opsVersion(ch)
		}
		routes = append(routes, notificationRoute{ID: ch.ID, Type: ch.Type, Version: version})
	}
	return routes, nil
}

func (store *AdminNotificationStore) Resolve(ctx context.Context, id string) (NotificationDestination, error) {
	read := store.reader(ctx)
	saved, err := read.channels()
	if err != nil {
		return NotificationDestination{}, err
	}
	for _, channel := range saved.Channels {
		if channel.ID != id {
			continue
		}
		var sources notificationEmailSources
		if channel.Type == "email" {
			sources = store.emailSources(ctx, read, channel.Source == "ops")
		}
		destination, reason := store.destination(channel, sources)
		if reason != "" {
			return NotificationDestination{}, infraerrors.BadRequest(reason, "通知渠道当前不可用")
		}
		return destination, nil
	}
	return NotificationDestination{}, infraerrors.NotFound("not_configured", "通知渠道不存在")
}

// EnabledTelegramDestinations returns all enabled and usable Telegram notification
// destinations so operational alerts can reuse the configured admin Telegram channels.
func (store *AdminNotificationStore) EnabledTelegramDestinations(ctx context.Context) ([]NotificationDestination, error) {
	if store == nil {
		return nil, nil
	}
	read := store.reader(ctx)
	saved, err := read.channels()
	if err != nil {
		return nil, err
	}
	var destinations []NotificationDestination
	for _, channel := range saved.Channels {
		if !channel.Enabled || channel.Type != "telegram" {
			continue
		}
		dest, reason := store.destination(channel, notificationEmailSources{})
		if reason != "" {
			continue
		}
		destinations = append(destinations, dest)
	}
	return destinations, nil
}
