package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// The Bot API puts credentials in the path. Keep these requests off shared
// tracing transports and never return a transport error or a response body.
type notificationTelegram struct {
	client *http.Client
	mu     sync.Mutex
	until  map[string]time.Time
}

func newNotificationTelegram() *notificationTelegram {
	return &notificationTelegram{
		client: &http.Client{
			Transport: &http.Transport{IdleConnTimeout: time.Minute, MaxResponseHeaderBytes: 32 << 10},
			Timeout:   10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		until: make(map[string]time.Time),
	}
}

func (t *notificationTelegram) pause(id string, seconds int64) {
	if seconds <= 0 {
		seconds = 60
	}
	now := time.Now()
	until := now.Add(time.Duration(min(seconds, 1<<31-1)) * time.Second)
	t.mu.Lock()
	defer t.mu.Unlock()
	for key, deadline := range t.until {
		if !now.Before(deadline) {
			delete(t.until, key)
		}
	}
	if until.After(t.until[id]) {
		t.until[id] = until
	}
}

func (t *notificationTelegram) send(ctx context.Context, dest NotificationDestination, text, link string) NotificationDeliveryResult {
	t.mu.Lock()
	paused := time.Now().Before(t.until[dest.ID])
	t.mu.Unlock()
	if paused {
		return notificationFailure("rate_limited")
	}
	if dest.BotToken == "" || dest.ChatID == "" {
		return notificationFailure("not_configured")
	}
	payload := map[string]any{
		"chat_id": dest.ChatID, "text": text,
		"link_preview_options": map[string]bool{"is_disabled": true},
	}
	if link != "" {
		payload["reply_markup"] = map[string]any{
			"inline_keyboard": [][]map[string]string{{{"text": "查看审核记录", "url": link}}},
		}
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return notificationFailure("unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+dest.BotToken+"/sendMessage", bytes.NewReader(data))
	if err != nil {
		return notificationFailure("not_configured")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		if notificationTimeout(err) {
			return notificationFailure("timeout")
		}
		return notificationFailure("unknown")
	}
	defer func() { _ = resp.Body.Close() }()
	const maxResponseBytes = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	var result struct {
		OK         *bool `json:"ok"`
		ErrorCode  int   `json:"error_code"`
		Parameters struct {
			RetryAfter int64 `json:"retry_after"`
		} `json:"parameters"`
	}
	valid := err == nil && len(raw) <= maxResponseBytes && json.Unmarshal(raw, &result) == nil
	if resp.StatusCode == http.StatusTooManyRequests || (valid && result.ErrorCode == http.StatusTooManyRequests) {
		header, _ := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 64)
		if header < result.Parameters.RetryAfter {
			header = result.Parameters.RetryAfter
		}
		t.pause(dest.ID, header)
		return notificationFailure("rate_limited")
	}
	if resp.StatusCode != http.StatusOK {
		return notificationFailure("target_rejected")
	}
	if !valid || result.OK == nil {
		return notificationFailure("unknown")
	}
	if !*result.OK || result.ErrorCode != 0 {
		return notificationFailure("target_rejected")
	}
	return NotificationDeliveryResult{Status: "accepted", Accepted: 1, At: time.Now().UTC()}
}
