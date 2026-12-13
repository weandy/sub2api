package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

var (
	notificationIDPattern     = regexp.MustCompile(`^ch_[a-f0-9]{32}$`)
	notificationUnsafeName    = regexp.MustCompile(`[[:cntrl:]@:]|^[+-]?[0-9]+$|[0-9]{6,}`)
	notificationBotPattern    = regexp.MustCompile(`^[1-9][0-9]{0,19}:[a-zA-Z0-9_-]{1,128}$`)
	errNotificationRecipients = infraerrors.BadRequest("notification_invalid_recipients", "请逐项填写有效的收件邮箱")
	errNotificationOps        = infraerrors.BadRequest("ops_unavailable", "运维告警收件人当前不可用")
	errNotificationToken      = infraerrors.BadRequest("credential_unavailable", "机器人凭据不可用，请检查持久加密密钥并重新配置")
)

func ValidNotificationChannelID(id string) bool {
	return notificationIDPattern.MatchString(id)
}

type NotificationChannelsView struct {
	Channels              []NotificationChannelView `json:"channels"`
	OpsAvailable          bool                      `json:"ops_available"`
	SMTPConfigured        bool                      `json:"smtp_configured"`
	TokenStorageAvailable bool                      `json:"token_storage_available"`
}

type NotificationChannelView struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Type            string   `json:"type"`
	Enabled         bool     `json:"enabled"`
	Available       bool     `json:"available"`
	Reason          string   `json:"reason"`
	Version         int64    `json:"version"`
	Source          string   `json:"source"`
	Recipients      []string `json:"recipients"`
	Language        string   `json:"language"`
	ChatID          string   `json:"chat_id"`
	TokenConfigured bool     `json:"token_configured"`
}

type NotificationChannelOption struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
}

type NotificationChannelsInput struct {
	Channels []NotificationChannelInput `json:"channels"`
}

type NotificationChannelInput struct {
	ID         string   `json:"id,omitempty"`
	Name       string   `json:"name"`
	Type       string   `json:"type"`
	Enabled    bool     `json:"enabled"`
	Source     string   `json:"source,omitempty"`
	Recipients []string `json:"recipients,omitempty"`
	Language   string   `json:"language,omitempty"`
	ChatID     string   `json:"chat_id,omitempty"`
	BotToken   string   `json:"bot_token,omitempty"`
	ClearToken bool     `json:"clear_token,omitempty"`
}

func (input *NotificationChannelsInput) UnmarshalJSON(data []byte) error {
	type channelFields NotificationChannelInput
	var decoded struct {
		Channels []struct {
			channelFields
			Enabled *bool `json:"enabled"`
		} `json:"channels"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&decoded) != nil || decoded.Channels == nil {
		return errNotificationInput
	}
	channels := make([]NotificationChannelInput, 0, len(decoded.Channels))
	for _, channel := range decoded.Channels {
		if channel.Enabled == nil {
			return errNotificationInput
		}
		channel.channelFields.Enabled = *channel.Enabled
		channels = append(channels, NotificationChannelInput(channel.channelFields))
	}
	input.Channels = channels
	return nil
}

type NotificationDestination struct {
	ID         string    `json:"-"`
	Type       string    `json:"-"`
	Language   string    `json:"-"`
	ChatID     string    `json:"-"`
	BotToken   string    `json:"-"`
	Recipients []string  `json:"-"`
	Enabled    bool      `json:"-"`
	Version    int64     `json:"-"`
	UpdatedAt  time.Time `json:"-"`
}

func (NotificationDestination) String() string   { return "[notification destination]" }
func (NotificationDestination) GoString() string { return "[notification destination]" }

type storedNotificationChannel struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Type            string    `json:"type"`
	Enabled         bool      `json:"enabled"`
	Source          string    `json:"source"`
	Recipients      []string  `json:"recipients,omitempty"`
	Language        string    `json:"language"`
	ChatID          string    `json:"chat_id,omitempty"`
	TokenCiphertext string    `json:"token_ciphertext,omitempty"`
	Version         int64     `json:"version"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type notificationEmailSources struct {
	smtpConfigured bool
	smtpUpdatedAt  time.Time
	opsReason      string
	opsRecipients  []string
	opsUpdatedAt   time.Time
}

func (store *AdminNotificationStore) emailSources(ctx context.Context, read notificationRead, includeOps bool) notificationEmailSources {
	sources := notificationEmailSources{opsReason: "ops_unavailable"}
	if host, err := read(SettingKeySMTPHost); err == nil && host != nil && strings.TrimSpace(host.Value) != "" {
		sources.smtpConfigured = true
		sources.smtpUpdatedAt = host.UpdatedAt
	}
	if !includeOps || store.ops == nil || adminaccess.FromContext(ctx) != nil || store.ops.RequireMonitoringEnabled(ctx) != nil {
		return sources
	}
	monitoring, err := read(SettingKeyOpsMonitoringEnabled)
	if err != nil && !errors.Is(err, ErrSettingNotFound) {
		return sources
	}
	if err == nil && (monitoring == nil || !parseOpsMonitoringEnabled(monitoring.Value)) {
		return sources
	}
	row, err := read(SettingKeyOpsEmailNotificationConfig)
	if err != nil || row == nil || row.UpdatedAt.IsZero() {
		return sources
	}
	cfg, err := parseOpsEmailNotificationConfig(row.Value)
	if err != nil || !cfg.Alert.Enabled {
		return sources
	}
	if len(cfg.Alert.Recipients) == 0 {
		sources.opsReason = "ops_empty"
		return sources
	}
	recipients, err := notificationRecipients(cfg.Alert.Recipients)
	if err != nil {
		return sources
	}
	sources.opsReason = ""
	sources.opsRecipients = recipients
	sources.opsUpdatedAt = row.UpdatedAt
	if monitoring != nil && monitoring.UpdatedAt.After(sources.opsUpdatedAt) {
		sources.opsUpdatedAt = monitoring.UpdatedAt
	}
	return sources
}

func validNotificationName(name string) bool {
	trimmed := strings.TrimSpace(name)
	return trimmed != "" && !strings.ContainsAny(name, "\r\n") && utf8.RuneCountInString(trimmed) <= 64 && !notificationUnsafeName.MatchString(trimmed)
}

func notificationRecipients(input []string) ([]string, error) {
	for _, raw := range input {
		address, err := parseSMTPAddress(raw, "recipient")
		if err != nil || address.Address != strings.TrimSpace(raw) || len(address.Address) > 254 {
			return nil, errNotificationRecipients
		}
	}
	return normalizeEmails(input), nil
}

func validNotificationChatID(chatID string) bool {
	number, err := strconv.ParseInt(chatID, 10, 64)
	return err == nil && number != 0 && strconv.FormatInt(number, 10) == chatID
}

func notificationTokenPrefix(id string) string {
	return "sub2api:admin-notification:telegram:v1:" + id + ":"
}

func (store *AdminNotificationStore) botToken(channel storedNotificationChannel) (string, bool) {
	if !store.tokenStorage || channel.TokenCiphertext == "" {
		return "", false
	}
	plain, err := store.encryptor.Decrypt(channel.TokenCiphertext)
	token, ok := strings.CutPrefix(plain, notificationTokenPrefix(channel.ID))
	if err != nil || !ok || !notificationBotPattern.MatchString(token) {
		return "", false
	}
	return token, true
}

func (store *AdminNotificationStore) buildChannels(previous []storedNotificationChannel, input []NotificationChannelInput, sources notificationEmailSources) ([]storedNotificationChannel, error) {
	existing := make(map[string]storedNotificationChannel, len(previous))
	for _, channel := range previous {
		existing[channel.ID] = channel
	}
	next := make([]storedNotificationChannel, 0, len(input))
	for _, item := range input {
		old, found := existing[item.ID]
		if item.ID == "" {
			item.ID = "ch_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		} else if !found || old.Type != item.Type {
			return nil, errNotificationChannel
		}
		delete(existing, item.ID)
		channel, err := store.buildChannel(old, item, sources)
		if err != nil {
			return nil, err
		}
		channel.Version = old.Version
		if channel.Name != old.Name || channel.Enabled != old.Enabled || channel.Language != old.Language ||
			channel.Source != old.Source || !slices.Equal(channel.Recipients, old.Recipients) ||
			channel.ChatID != old.ChatID || channel.TokenCiphertext != old.TokenCiphertext {
			channel.Version++
		} else {
			channel.UpdatedAt = old.UpdatedAt
		}
		next = append(next, channel)
	}
	return next, nil
}

func (store *AdminNotificationStore) buildChannel(old storedNotificationChannel, input NotificationChannelInput, sources notificationEmailSources) (storedNotificationChannel, error) {
	channel := storedNotificationChannel{
		ID: input.ID, Name: strings.TrimSpace(input.Name), Type: input.Type, Enabled: input.Enabled,
		Source: input.Source, Language: input.Language,
	}
	if channel.Language == "" {
		channel.Language = "zh"
	}
	if channel.Source == "" {
		channel.Source = "direct"
	}
	if !validNotificationName(input.Name) || (channel.Language != "zh" && channel.Language != "en") {
		return storedNotificationChannel{}, errNotificationChannel
	}
	switch channel.Type {
	case "email":
		if input.ChatID != "" || input.BotToken != "" || input.ClearToken {
			return storedNotificationChannel{}, errNotificationChannel
		}
		switch channel.Source {
		case "ops":
			if len(input.Recipients) > 0 {
				return storedNotificationChannel{}, errNotificationChannel
			}
			if sources.opsReason != "" && (old.Source != "ops" || (!old.Enabled && channel.Enabled)) {
				return storedNotificationChannel{}, errNotificationOps
			}
		case "direct":
			recipients, err := notificationRecipients(input.Recipients)
			if err != nil || (channel.Enabled && len(recipients) == 0) {
				return storedNotificationChannel{}, errNotificationRecipients
			}
			channel.Recipients = recipients
		default:
			return storedNotificationChannel{}, errNotificationChannel
		}
	case "telegram":
		if channel.Source != "direct" || len(input.Recipients) != 0 ||
			(input.ChatID != "" && (!validNotificationChatID(input.ChatID) || strings.Contains(channel.Name, input.ChatID))) ||
			(input.ClearToken && (channel.Enabled || input.BotToken != "")) {
			return storedNotificationChannel{}, errNotificationChannel
		}
		channel.ChatID = input.ChatID
		switch {
		case input.ClearToken:
			channel.TokenCiphertext = ""
		case input.BotToken != "":
			if !store.tokenStorage {
				return storedNotificationChannel{}, errNotificationToken
			}
			if !notificationBotPattern.MatchString(input.BotToken) {
				return storedNotificationChannel{}, errNotificationChannel
			}
			ciphertext, err := store.encryptor.Encrypt(notificationTokenPrefix(channel.ID) + input.BotToken)
			if err != nil || ciphertext == "" {
				return storedNotificationChannel{}, errNotificationToken
			}
			channel.TokenCiphertext = ciphertext
		default:
			channel.TokenCiphertext = old.TokenCiphertext
		}
		if channel.Enabled && (channel.ChatID == "" || channel.TokenCiphertext == "") {
			return storedNotificationChannel{}, errNotificationChannel
		}
		if channel.Enabled && (!old.Enabled || channel.ChatID != old.ChatID || input.BotToken != "") {
			if _, ok := store.botToken(channel); !ok {
				return storedNotificationChannel{}, errNotificationToken
			}
		}
	default:
		return storedNotificationChannel{}, errNotificationChannel
	}
	return channel, nil
}

func (sources notificationEmailSources) opsVersion(channel storedNotificationChannel) int64 {
	payload := strings.Join([]string{channel.ID, strconv.FormatInt(channel.Version, 10),
		sources.opsUpdatedAt.UTC().Format(time.RFC3339Nano), strings.Join(sources.opsRecipients, "\x00")}, "\x00")
	digest := sha256.Sum256([]byte(payload))
	return 1<<52 | int64(binary.BigEndian.Uint64(digest[:8])>>12)
}

func (store *AdminNotificationStore) destination(channel storedNotificationChannel, sources notificationEmailSources) (NotificationDestination, string) {
	target := NotificationDestination{
		ID: channel.ID, Type: channel.Type, Language: channel.Language, Enabled: channel.Enabled,
		Version: channel.Version, UpdatedAt: channel.UpdatedAt,
	}
	if channel.Language != "zh" && channel.Language != "en" {
		return target, "not_configured"
	}
	switch channel.Type {
	case "email":
		if channel.ChatID != "" || channel.TokenCiphertext != "" {
			return target, "not_configured"
		}
		switch channel.Source {
		case "ops":
			target.Version = sources.opsVersion(channel)
			if sources.opsReason != "" {
				return target, sources.opsReason
			}
			if len(sources.opsRecipients) == 0 || len(channel.Recipients) != 0 {
				return target, "not_configured"
			}
			target.Recipients = sources.opsRecipients
			if sources.opsUpdatedAt.After(target.UpdatedAt) {
				target.UpdatedAt = sources.opsUpdatedAt
			}
		case "direct":
			recipients, err := notificationRecipients(channel.Recipients)
			if err != nil || len(recipients) == 0 {
				return target, "not_configured"
			}
			target.Recipients = recipients
		default:
			return target, "not_configured"
		}
		if !sources.smtpConfigured {
			return target, "smtp_not_configured"
		}
		if sources.smtpUpdatedAt.After(target.UpdatedAt) {
			target.UpdatedAt = sources.smtpUpdatedAt
		}
	case "telegram":
		if !validNotificationChatID(channel.ChatID) || channel.TokenCiphertext == "" ||
			channel.Source != "direct" || len(channel.Recipients) != 0 {
			return target, "not_configured"
		}
		token, ok := store.botToken(channel)
		if !ok {
			return target, "credential_unavailable"
		}
		target.ChatID, target.BotToken = channel.ChatID, token
	default:
		return target, "not_configured"
	}
	return target, ""
}

func (store *AdminNotificationStore) status(channel storedNotificationChannel, sources notificationEmailSources) (int64, string) {
	target, reason := store.destination(channel, sources)
	if !channel.Enabled && reason == "" {
		reason = "disabled"
	}
	return target.Version, reason
}

func (store *AdminNotificationStore) channelView(channels []storedNotificationChannel, sources notificationEmailSources) NotificationChannelsView {
	view := NotificationChannelsView{
		Channels: make([]NotificationChannelView, 0, len(channels)), OpsAvailable: sources.opsReason == "",
		SMTPConfigured: sources.smtpConfigured, TokenStorageAvailable: store.tokenStorage,
	}
	for _, channel := range channels {
		version, reason := store.status(channel, sources)
		item := NotificationChannelView{
			ID: channel.ID, Name: channel.Name, Type: channel.Type, Enabled: channel.Enabled,
			Available: reason == "", Reason: reason, Version: version,
			Source: channel.Source, Recipients: []string{}, Language: channel.Language,
			ChatID: channel.ChatID, TokenConfigured: channel.TokenCiphertext != "",
		}
		if channel.Type == "email" && channel.Source == "direct" {
			item.Recipients = append(item.Recipients, channel.Recipients...)
		}
		view.Channels = append(view.Channels, item)
	}
	return view
}
