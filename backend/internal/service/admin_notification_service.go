package service

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type notificationRoutingStore interface {
	Subscription(context.Context) (RiskNotificationSubscription, int64, error)
	routes(context.Context, []string) ([]notificationRoute, error)
	Resolve(context.Context, string) (NotificationDestination, error)
}

type telegramDestinationsStore interface {
	EnabledTelegramDestinations(context.Context) ([]NotificationDestination, error)
}

// Only IDs, revisions and the already minimized event may cross a queue.
type notificationJob struct {
	event               RiskAdminEvent
	channel             notificationRoute
	subscriptionVersion int64
	highlightBan        bool
}

type NotificationDeliveryResult struct {
	Status   string    `json:"status"`
	Accepted int       `json:"accepted"`
	Failed   int       `json:"failed"`
	Reason   string    `json:"reason,omitempty"`
	At       time.Time `json:"at"`
}

type NotificationResultCache interface {
	Save(ctx context.Context, id string, version int64, result NotificationDeliveryResult) error
	Latest(ctx context.Context, versions map[string]int64) (map[string]NotificationDeliveryResult, error)
}

func (s *AdminNotificationService) remember(ctx context.Context, id string, version int64, result NotificationDeliveryResult) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.results.Save(ctx, id, version, result); err != nil {
		slog.Warn("admin notification result storage unavailable")
	}
}

func (s *AdminNotificationService) LastResults(ctx context.Context, view NotificationChannelsView) map[string]NotificationDeliveryResult {
	versions := make(map[string]int64, len(view.Channels))
	for _, ch := range view.Channels {
		versions[ch.ID] = ch.Version
	}
	results, err := s.results.Latest(ctx, versions)
	if err != nil {
		slog.Warn("admin notification results unavailable")
		return map[string]NotificationDeliveryResult{}
	}
	return results
}

type AdminNotificationService struct {
	store       notificationRoutingStore
	frontendURL func(context.Context) string
	sendEmail   func(context.Context, NotificationEmailSendInput) error
	testEmail   func(context.Context, string, string, string) error
	telegram    *notificationTelegram
	results     NotificationResultCache

	ctx      context.Context
	cancel   context.CancelFunc
	events   chan RiskAdminEvent
	emails   chan notificationJob
	messages chan notificationJob
	workers  sync.WaitGroup
	dropped  atomic.Uint64
}

func NewAdminNotificationService(store *AdminNotificationStore, settings *SettingService, templates *NotificationEmailService, smtp *EmailService, results NotificationResultCache, moderation *ContentModerationService) *AdminNotificationService {
	ctx, cancel := context.WithCancel(context.Background())
	s := &AdminNotificationService{
		store: store, frontendURL: settings.GetFrontendURL,
		sendEmail: templates.Send, testEmail: smtp.SendEmail,
		telegram: newNotificationTelegram(), results: results,
		ctx: ctx, cancel: cancel,
		events: make(chan RiskAdminEvent, 128), emails: make(chan notificationJob, 128), messages: make(chan notificationJob, 128),
	}
	if moderation != nil {
		moderation.SetRiskAdminNotifier(s.Enqueue)
	}
	startNotificationWorker(s, s.events, 5*time.Second, s.route)
	for range 2 {
		startNotificationWorker(s, s.emails, time.Minute, s.deliver)
		startNotificationWorker(s, s.messages, 15*time.Second, s.deliver)
	}
	return s
}

func startNotificationWorker[T any](s *AdminNotificationService, queue <-chan T, timeout time.Duration, run func(context.Context, T)) {
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		for {
			select {
			case <-s.ctx.Done():
				return
			case item := <-queue:
				if s.ctx.Err() != nil {
					return
				}
				func() {
					defer func() {
						if recover() != nil {
							// A transport panic can include the request URL or an address.
							slog.Error("admin notification worker failed")
						}
					}()
					ctx, cancel := context.WithTimeout(s.ctx, timeout)
					defer cancel()
					run(ctx, item)
				}()
			}
		}
	}()
}

func (s *AdminNotificationService) Stop(ctx context.Context) {
	s.cancel()
	s.telegram.client.CloseIdleConnections()
	done := make(chan struct{})
	go func() { s.workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		// SMTP has its own socket deadlines and may outlive application cleanup.
		slog.Warn("admin notification shutdown timed out")
	}
}

func (s *AdminNotificationService) Enqueue(event RiskAdminEvent) {
	if s.ctx.Err() != nil || event.LogID <= 0 || event.CreatedAt.IsZero() {
		return
	}
	select {
	case s.events <- event:
	default:
		s.recordDrop()
	}
}

func (s *AdminNotificationService) recordDrop() {
	if n := s.dropped.Add(1); n == 1 || n%100 == 0 {
		slog.Warn("admin notification queue full", "dropped_total", n)
	}
}

func matchRiskNotification(sub RiskNotificationSubscription, event RiskAdminEvent) (match, highlightBan bool) {
	if !sub.Enabled || sub.UpdatedAt.After(event.CreatedAt) {
		return false, false
	}
	highlightBan = event.AutoBan && slices.Contains(sub.Events, "auto_ban")
	return highlightBan || slices.Contains(sub.Events, event.Kind), highlightBan
}

func (s *AdminNotificationService) route(ctx context.Context, event RiskAdminEvent) {
	sub, revision, err := s.store.Subscription(ctx)
	if err != nil {
		slog.Warn("admin notification subscription unavailable")
		return
	}
	match, highlight := matchRiskNotification(sub, event)
	if !match {
		return
	}
	channels, err := s.store.routes(ctx, sub.ChannelIDs)
	if err != nil {
		slog.Warn("admin notification channels unavailable")
		return
	}
	for _, ch := range channels {
		var queue chan notificationJob
		switch ch.Type {
		case "email":
			queue = s.emails
		case "telegram":
			queue = s.messages
		default:
			continue
		}
		job := notificationJob{event: event, channel: ch, subscriptionVersion: revision, highlightBan: highlight}
		select {
		case queue <- job:
		default:
			s.recordDrop()
			s.remember(ctx, ch.ID, ch.Version, notificationFailure("queue_full"))
		}
	}
}

// Resolve again before each external call, including each address of a shared
// mailing list. A queued event must never follow a change of destination.
func (s *AdminNotificationService) current(ctx context.Context, job notificationJob) (NotificationDestination, bool) {
	sub, revision, err := s.store.Subscription(ctx)
	match, _ := matchRiskNotification(sub, job.event)
	if err != nil || revision != job.subscriptionVersion || !match || !slices.Contains(sub.ChannelIDs, job.channel.ID) {
		return NotificationDestination{}, false
	}
	dest, err := s.store.Resolve(ctx, job.channel.ID)
	return dest, err == nil && dest.Enabled && dest.ID == job.channel.ID && dest.Type == job.channel.Type &&
		dest.Version == job.channel.Version && !dest.UpdatedAt.After(job.event.CreatedAt) && ctx.Err() == nil
}

func (s *AdminNotificationService) deliver(ctx context.Context, job notificationJob) {
	link := riskReviewURL(s.frontendURL(ctx), job.event.LogID)
	dest, ok := s.current(ctx, job)
	if !ok {
		return
	}
	var result NotificationDeliveryResult
	switch dest.Type {
	case "telegram":
		result = s.telegram.send(ctx, dest, job.event.TelegramText(job.highlightBan), link)
	case "email":
		result = sendNotificationEmails(ctx, dest.Recipients, func(recipient string) error {
			return s.sendEmail(ctx, job.event.EmailInput(dest.Language, recipient, link, job.highlightBan))
		}, func() bool {
			_, ok := s.current(ctx, job)
			return ok
		})
	default:
		return
	}
	s.remember(s.ctx, dest.ID, dest.Version, result)
}

// TestChannel cannot be used to submit content or a destination. Disabled,
// fully configured channels can be checked before enabling a subscription.
func (s *AdminNotificationService) TestChannel(ctx context.Context, id string, version int64) (NotificationDeliveryResult, error) {
	dest, err := s.store.Resolve(ctx, id)
	if err != nil {
		return NotificationDeliveryResult{}, err
	}
	if dest.ID != id || version != dest.Version {
		return NotificationDeliveryResult{}, infraerrors.Conflict("CHANNEL_CHANGED", "Reload notification channels before testing")
	}
	const text = "系统通知渠道测试。这是一条测试消息，无需处理。"
	switch dest.Type {
	case "telegram":
		return s.telegram.send(ctx, dest, text, ""), nil
	case "email":
		subject, body := "系统通知渠道测试", text
		if dest.Language == "en" {
			subject, body = "Notification channel test", "This is a test notification. No action is required."
		}
		return sendNotificationEmails(ctx, dest.Recipients, func(recipient string) error {
			return s.testEmail(ctx, recipient, subject, body)
		}, func() bool {
			current, err := s.store.Resolve(ctx, id)
			return err == nil && current.ID == id && current.Type == dest.Type && current.Version == version
		}), nil
	default:
		return NotificationDeliveryResult{}, infraerrors.BadRequest("INVALID_CHANNEL", "Unsupported notification channel")
	}
}

// NotifyOpsAlert sends an operational alert message to all enabled Telegram channels.
func (s *AdminNotificationService) NotifyOpsAlert(ctx context.Context, text string) int {
	if s == nil || s.store == nil || s.telegram == nil {
		return 0
	}
	msg := strings.TrimSpace(text)
	if msg == "" {
		return 0
	}
	lister, ok := s.store.(telegramDestinationsStore)
	if !ok {
		return 0
	}
	destinations, err := lister.EnabledTelegramDestinations(ctx)
	if err != nil {
		slog.Warn("admin notification telegram destinations unavailable")
		return 0
	}
	accepted := 0
	for _, dest := range destinations {
		if ctx.Err() != nil {
			break
		}
		sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		result := s.telegram.send(sendCtx, dest, msg, "")
		cancel()
		if s.results != nil {
			rememberCtx := s.ctx
			if rememberCtx == nil {
				rememberCtx = context.Background()
			}
			s.remember(rememberCtx, dest.ID, dest.Version, result)
		}
		accepted += result.Accepted
	}
	return accepted
}

func sendNotificationEmails(ctx context.Context, recipients []string, send func(string) error, stillCurrent func() bool) NotificationDeliveryResult {
	if len(recipients) == 0 {
		return notificationFailure("not_configured")
	}
	result := NotificationDeliveryResult{Status: "accepted"}
	for i, recipient := range recipients {
		if ctx.Err() != nil || (i != 0 && !stillCurrent()) {
			result.Failed += len(recipients) - i
			result.Reason = "unavailable"
			break
		}
		if err := send(recipient); err != nil {
			result.Failed++
			if notificationTimeout(err) {
				result.Reason = "timeout"
			} else if result.Reason == "" {
				result.Reason = "target_rejected"
			}
		} else {
			result.Accepted++
		}
	}
	if result.Failed > 0 {
		result.Status = "partial"
		if result.Accepted == 0 {
			result.Status = "failed"
			if result.Reason == "timeout" {
				result.Status = "unknown"
			}
		}
	}
	result.At = time.Now().UTC()
	return result
}

func notificationTimeout(err error) bool {
	var network net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &network) && network.Timeout())
}

func notificationFailure(reason string) NotificationDeliveryResult {
	status := "failed"
	if reason == "timeout" || reason == "unknown" {
		status = "unknown"
	}
	return NotificationDeliveryResult{Status: status, Failed: 1, Reason: reason, At: time.Now().UTC()}
}

func riskReviewURL(base string, logID int64) string {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(base, "?#\\") || strings.Contains(u.Path, `\`) || logID <= 0 || logID > 1<<53-1 {
		return ""
	}
	u = u.JoinPath("admin", "risk-control")
	u.RawQuery = "log_id=" + strconv.FormatInt(logID, 10)
	return u.String()
}
