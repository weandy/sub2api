package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ratelimit "github.com/Wei-Shaw/sub2api/internal/middleware"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type notificationHandlerStub struct {
	notificationSettings
	limits           []string
	failing, blocked bool
	sent, saved      int
}

func (s *notificationHandlerStub) Channels(context.Context) (service.NotificationChannelsView, int64, error) {
	return service.NotificationChannelsView{Channels: []service.NotificationChannelView{}}, 3, nil
}

func (s *notificationHandlerStub) Subscription(context.Context) (service.RiskNotificationSubscription, int64, error) {
	return service.RiskNotificationSubscription{ChannelIDs: []string{}, Events: []string{"engine", "auto_ban"}}, 0, nil
}

func (s *notificationHandlerStub) SaveSubscription(_ context.Context, version int64, input service.RiskNotificationSubscription) (service.RiskNotificationSubscription, int64, error) {
	if version != 0 {
		return service.RiskNotificationSubscription{}, 0, infraerrors.Conflict("CHANGED", "Reload")
	}
	s.saved++
	return input, 1, nil
}

func (s *notificationHandlerStub) Allow(_ context.Context, key string, _ int, _ time.Duration) (ratelimit.AllowResult, error) {
	s.limits = append(s.limits, key)
	if s.failing {
		return ratelimit.AllowResult{}, errors.New("private-canary")
	}
	return ratelimit.AllowResult{Allowed: !s.blocked, RetryAfter: time.Minute}, nil
}

func (s *notificationHandlerStub) LastResults(context.Context, service.NotificationChannelsView) map[string]service.NotificationDeliveryResult {
	return nil
}

func (s *notificationHandlerStub) TestChannel(_ context.Context, _ string, version int64) (service.NotificationDeliveryResult, error) {
	if version != 2 {
		return service.NotificationDeliveryResult{}, infraerrors.Conflict("CHANGED", "Reload")
	}
	s.sent++
	return service.NotificationDeliveryResult{Status: "accepted", Accepted: 1}, nil
}

func TestAdminNotificationHandlerStrictWritesAndTestLimits(t *testing.T) {
	stub := &notificationHandlerStub{}
	h := &AdminNotificationHandler{store: stub, delivery: stub, limiter: stub}
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 11}) })
	r.PUT("/subscription", h.SaveSubscription)
	r.PUT("/channels", h.SaveChannels)
	r.POST("/channels/:id/test", h.Test)
	request := func(path, tag, body string, expected int) *httptest.ResponseRecorder {
		t.Helper()
		method := http.MethodPut
		if strings.HasSuffix(path, "/test") {
			method = http.MethodPost
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("If-Match", tag)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, expected, rec.Code)
		require.NotContains(t, rec.Body.String(), "private-canary")
		return rec
	}
	const sub = `{"enabled":false,"events":[],"channel_ids":[]}`
	for _, tag := range []string{"", "0", `"-1"`, `"0","1"`, `W/"0"`} {
		request("/subscription", tag, sub, 400)
	}
	for _, body := range []string{`{}`, `null`, `{"enabled":true}`, sub + `{}`, `{"enabled":false,"events":[],"channel_ids":[],"bot_token":"private-canary"}`} {
		request("/subscription", `"0"`, body, 400)
	}
	for _, body := range []string{`{}`, `null`, `{"channels":null}`, `{"channels":[{"recipients":[],"unsupported":"private-canary"}]}`} {
		request("/channels", `"0"`, body, 400)
	}
	request("/subscription", `"1"`, sub, 409)
	require.Zero(t, stub.saved)
	rec := request("/subscription", `"0"`, sub, 200)
	require.Equal(t, `"1"`, rec.Header().Get("ETag"))
	require.Equal(t, "1", rec.Header().Get("X-Notification-Version"))
	require.JSONEq(t, `{"code":0,"message":"success","data":`+sub+`}`, rec.Body.String())

	r.GET("/subscription", h.Subscription)
	r.GET("/channels", h.Channels)
	for _, tc := range []struct {
		path    string
		etag    string
		version string
	}{
		{path: "/subscription", etag: `"0"`, version: "0"},
		{path: "/channels", etag: `"3"`, version: "3"},
	} {
		getRec := httptest.NewRecorder()
		r.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		require.Equal(t, http.StatusOK, getRec.Code)
		require.Equal(t, tc.etag, getRec.Header().Get("ETag"))
		require.Equal(t, tc.version, getRec.Header().Get("X-Notification-Version"))
	}
	const id = "ch_0123456789abcdef0123456789abcdef"
	const testPath = "/channels/" + id + "/test"
	request("/channels/ch_2/test", "", `{"version":2}`, 400)
	for _, body := range []string{`{}`, `{"version":2,"recipient":"private-canary"}`, `{"version":2,"text":"private-canary"}`, `{"version":2}[]`} {
		request(testPath, "", body, 400)
	}
	require.Empty(t, stub.limits)
	stub.failing = true
	request(testPath, "", `{"version":2}`, 503)
	stub.failing, stub.blocked = false, true
	rec = request(testPath, "", `{"version":2}`, 429)
	require.Equal(t, "60", rec.Header().Get("Retry-After"))
	stub.blocked = false
	request(testPath, "", `{"version":1}`, 409)
	require.Zero(t, stub.sent)
	request(testPath, "", `{"version":2}`, 200)
	require.Contains(t, stub.limits, "notification_test:actor:11")
	require.Contains(t, stub.limits, "notification_test:channel:"+id)
	require.Equal(t, 1, stub.sent)
}
