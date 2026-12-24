package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/candy"
)

func candyBody(model string, cfg candy.ProbeSettings, oauth bool) ([]byte, error) {
	body := map[string]any{"model": model, "stream": true, "store": false}
	if cfg.Protocol == "chat" {
		// Keep the route fingerprint of existing receipt-backed plans intact.
		if cfg.Identity != "" {
			body["stream_options"] = map[string]bool{"include_usage": true}
		}
		body["messages"] = []map[string]string{{"role": "user", "content": candy.Prompt}}
		body["reasoning_effort"] = cfg.Effort
		body["max_completion_tokens"] = cfg.Output
	} else {
		body["input"] = []map[string]string{{"role": "user", "content": candy.Prompt}}
		body["reasoning"] = map[string]string{"effort": cfg.Effort}
		body["max_output_tokens"] = cfg.Output
		if oauth {
			body["instructions"] = "You are a helpful assistant."
		}
	}
	return json.Marshal(body)
}

// One new HTTPS connection per attempt. No ambient proxies, shared protocol
// fallback, customer telemetry, redirects or retries on a reused connection.
func candyTransport() *http.Transport {
	return &http.Transport{DialContext: safeDialContext, DisableKeepAlives: true, DisableCompression: true,
		TLSHandshakeTimeout: 10 * time.Second, MaxResponseHeaderBytes: 32 << 10}
}

func sendCandy(ctx context.Context, transport http.RoundTripper, target, token string, headers http.Header, idHeader, correlation, protocol, model, effort string, body []byte) (candy.ProbeResult, string) {
	fail := func(reason string) candy.ProbeResult {
		return candy.ProbeResult{Verdict: "availability", Reason: reason}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return fail("protocol_error"), ""
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Client-Request-Id", correlation)
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return fail("timeout"), ""
		}
		return fail("interrupted"), ""
	}
	defer resp.Body.Close()
	var upstream string
	if ids := resp.Header.Values(idHeader); len(ids) == 1 && candy.ValidModel(ids[0]) {
		upstream = ids[0]
	}
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return fail("auth"), upstream
	case resp.StatusCode == 429:
		r := fail("rate_limit")
		value := strings.TrimSpace(resp.Header.Get("Retry-After"))
		if seconds, err := strconv.ParseInt(value, 10, 32); err == nil && seconds > 0 {
			r.RetrySeconds = int(seconds)
		} else if until, err := http.ParseTime(value); err == nil && until.After(time.Now()) {
			r.RetrySeconds = int(time.Until(until)/time.Second) + 1
		}
		return r, upstream
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return fail("redirect"), upstream
	case resp.StatusCode != 200:
		return fail("http_error"), upstream
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "text/event-stream" {
		return fail("protocol_error"), upstream
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, candy.MaxStreamBytes+1))
	if err != nil {
		return fail("interrupted"), upstream
	}
	return candy.ParseProbeStream(protocol, model, effort, data), upstream
}
