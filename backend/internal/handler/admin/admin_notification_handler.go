package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	ratelimit "github.com/Wei-Shaw/sub2api/internal/middleware"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type notificationSettings interface {
	Channels(context.Context) (service.NotificationChannelsView, int64, error)
	Options(context.Context) ([]service.NotificationChannelOption, error)
	SaveChannels(context.Context, int64, service.NotificationChannelsInput) (service.NotificationChannelsView, int64, error)
	Subscription(context.Context) (service.RiskNotificationSubscription, int64, error)
	SaveSubscription(context.Context, int64, service.RiskNotificationSubscription) (service.RiskNotificationSubscription, int64, error)
}

type AdminNotificationHandler struct {
	store    notificationSettings
	delivery interface {
		LastResults(context.Context, service.NotificationChannelsView) map[string]service.NotificationDeliveryResult
		TestChannel(context.Context, string, int64) (service.NotificationDeliveryResult, error)
	}
	limiter interface {
		Allow(context.Context, string, int, time.Duration) (ratelimit.AllowResult, error)
	}
}

func NewAdminNotificationHandler(store *service.AdminNotificationStore, delivery *service.AdminNotificationService, limiter *ratelimit.RateLimiter) *AdminNotificationHandler {
	return &AdminNotificationHandler{store: store, delivery: delivery, limiter: limiter}
}

func notificationInput(c *gin.Context, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil && decoder.Decode(new(any)) == io.EOF
}

const notificationVersionHeader = "X-Notification-Version"

func notificationETag(version int64) string {
	return `"` + strconv.FormatInt(version, 10) + `"`
}

func writeNotificationVersion(c *gin.Context, version int64) {
	c.Header("ETag", notificationETag(version))
	c.Header(notificationVersionHeader, strconv.FormatInt(version, 10))
}

func notificationVersion(c *gin.Context) (int64, bool) {
	tag := c.GetHeader("If-Match")
	if len(tag) < 3 || len(c.Request.Header.Values("If-Match")) != 1 {
		return 0, false
	}
	version, err := strconv.ParseInt(tag[1:len(tag)-1], 10, 64)
	return version, err == nil && version >= 0 && tag == notificationETag(version)
}

func notificationError(c *gin.Context, err error) {
	// Never pass a storage or network error through ErrorFrom's raw error log.
	code, status := infraerrors.ToHTTP(err)
	if code >= 500 {
		response.ErrorWithDetails(c, code, "Notification service unavailable", "unavailable", nil)
		return
	}
	response.ErrorWithDetails(c, code, status.Message, status.Reason, nil)
}

func (h *AdminNotificationHandler) Options(c *gin.Context) {
	options, err := h.store.Options(c.Request.Context())
	if err != nil {
		notificationError(c, err)
		return
	}
	response.Success(c, options)
}

func (h *AdminNotificationHandler) Channels(c *gin.Context) {
	view, version, err := h.store.Channels(c.Request.Context())
	h.channelResponse(c, view, version, err)
}

func (h *AdminNotificationHandler) SaveChannels(c *gin.Context) {
	version, ok := notificationVersion(c)
	var input service.NotificationChannelsInput
	if !ok || !notificationInput(c, &input) || input.Channels == nil {
		response.BadRequest(c, "Invalid notification channel settings or version")
		return
	}
	view, version, err := h.store.SaveChannels(c.Request.Context(), version, input)
	h.channelResponse(c, view, version, err)
}

func (h *AdminNotificationHandler) channelResponse(c *gin.Context, view service.NotificationChannelsView, version int64, err error) {
	if err != nil {
		notificationError(c, err)
		return
	}
	writeNotificationVersion(c, version)
	response.Success(c, struct {
		service.NotificationChannelsView
		LastResults map[string]service.NotificationDeliveryResult `json:"last_results"`
	}{view, h.delivery.LastResults(c.Request.Context(), view)})
}

func (h *AdminNotificationHandler) Subscription(c *gin.Context) {
	sub, version, err := h.store.Subscription(c.Request.Context())
	if err != nil {
		notificationError(c, err)
		return
	}
	writeNotificationVersion(c, version)
	response.Success(c, sub)
}

func (h *AdminNotificationHandler) SaveSubscription(c *gin.Context) {
	version, ok := notificationVersion(c)
	var input service.RiskNotificationSubscription
	if !ok || !notificationInput(c, &input) {
		response.BadRequest(c, "Invalid admin notification subscription or version")
		return
	}
	sub, version, err := h.store.SaveSubscription(c.Request.Context(), version, input)
	if err != nil {
		notificationError(c, err)
		return
	}
	writeNotificationVersion(c, version)
	response.Success(c, sub)
}

func (h *AdminNotificationHandler) Test(c *gin.Context) {
	actor, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || actor.UserID <= 0 {
		response.Forbidden(c, "Admin session required")
		return
	}
	id := c.Param("id")
	var input struct {
		Version int64 `json:"version"`
	}
	if !service.ValidNotificationChannelID(id) || !notificationInput(c, &input) || input.Version <= 0 {
		response.BadRequest(c, "Invalid notification channel test")
		return
	}
	ctx := c.Request.Context()
	for _, key := range []string{"actor:" + strconv.FormatInt(actor.UserID, 10), "channel:" + id} {
		result, err := h.limiter.Allow(ctx, "notification_test:"+key, 5, time.Minute)
		if err != nil {
			response.ErrorWithDetails(c, http.StatusServiceUnavailable, "Test unavailable", "unavailable", nil)
			return
		}
		if !result.Allowed {
			c.Header("Retry-After", strconv.Itoa(max(1, int(result.RetryAfter.Seconds()))))
			response.ErrorWithDetails(c, http.StatusTooManyRequests, "Too many channel tests", "rate_limited", nil)
			return
		}
	}
	result, err := h.delivery.TestChannel(ctx, id, input.Version)
	if err != nil {
		notificationError(c, err)
		return
	}
	response.Success(c, result)
}
