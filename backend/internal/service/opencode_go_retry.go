package service

import (
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

type openCodeFailureKind uint8

const (
	openCodeOther openCodeFailureKind = iota
	openCodeQuota
	openCodeCapacity
)

const (
	openCodeCapacityRetryMax                           = 3
	openCodeCapacityRetryMaxDelay                      = 30 * time.Second
	openCodeCapacityReason        GatewayFailureReason = "opencode_capacity_refused"
	openCodeCapacityMessage                            = "The inference service is overloaded. Please try again later."
)

var openCodeCapacityRetryHint = regexp.MustCompile(`(?i)\bretry shortly\s*\(after\s+([^\s()]+)\s+s\)`)

func openCodeErrorMessage(object gjson.Result) string {
	message := strings.TrimSpace(object.Get("message").String())
	const prefix = "Upstream request failed:"
	if len(message) >= len(prefix) && strings.EqualFold(message[:len(prefix)], prefix) {
		message = strings.TrimSpace(message[len(prefix):])
	}
	return message
}

func openCodeErrorObjects(body []byte, wrapped bool) []gjson.Result {
	if !gjson.ValidBytes(body) {
		return nil
	}
	root := gjson.ParseBytes(body)
	object := root.Get("error")
	if !object.IsObject() {
		object = root.Get("response.error")
	}
	if !object.IsObject() {
		return nil
	}
	objects := []gjson.Result{object}
	if !wrapped {
		return objects
	}
	for _, path := range []string{"error", "cause.error"} {
		if inner := object.Get(path); inner.IsObject() {
			return append(objects, inner)
		}
	}
	if message := openCodeErrorMessage(object); strings.HasPrefix(message, "{") && gjson.Valid(message) {
		inner := gjson.Parse(message)
		if inner.Get("error").IsObject() {
			inner = inner.Get("error")
		}
		objects = append(objects, inner)
	}
	return objects
}

func classifyOpenCodeFailure(account *Account, statusCode int, body []byte) openCodeFailureKind {
	if !isOpenCodeGoSubscription(account) || (statusCode != 429 && statusCode != 400) {
		return openCodeOther
	}
	if hit, _, _ := detectOpenAICyberPolicy(body); hit || isOpenAIContextWindowError("", body) || isOpenAIHTTPUpstreamAccessStateError(statusCode, "", body) || isOpenAIRequestBodyTooLargeError(statusCode, "", body) {
		return openCodeOther
	}
	for _, object := range openCodeErrorObjects(body, statusCode == 400) {
		code := strings.ToLower(strings.TrimSpace(object.Get("code").String()))
		kind := strings.ToLower(strings.TrimSpace(object.Get("type").String()))
		message := strings.ToLower(openCodeErrorMessage(object))
		for _, value := range []string{code, kind} {
			switch value {
			case "insufficient_quota", "quota_exceeded", "usage_limit_reached", "billing_error", "billing_hard_limit_reached", "subscription_expired", "insufficient_balance", "quota_exhausted":
				return openCodeQuota
			case "authentication_error", "invalid_api_key", "permission_error", "content_policy_violation", "safety_error", "context_length_exceeded", "request_too_large":
				return openCodeOther
			}
		}
		if strings.TrimSpace(object.Get("param").String()) != "" || isOpenAIContextWindowError(message, nil) {
			return openCodeOther
		}
		for _, phrase := range []string{"quota exhausted", "quota exceeded", "insufficient credits", "insufficient balance", "billing limit", "subscription expired", "usage limit reached"} {
			if strings.Contains(message, phrase) {
				return openCodeQuota
			}
		}
		switch code {
		case "ttft_admission_refused", "prefill_cap_refused", "overloaded":
			return openCodeCapacity
		case "":
			if strings.HasPrefix(message, "[ttft_admission_refused]") || strings.HasPrefix(message, "[prefill_cap_refused]") || strings.HasPrefix(message, "[overloaded]") || (kind == "server_error" && strings.EqualFold(message, openCodeCapacityMessage)) {
				return openCodeCapacity
			}
		default:
			return openCodeOther
		}
	}
	return openCodeOther
}

func isOpenCodeCapacityRefused(account *Account, statusCode int, body []byte) bool {
	return classifyOpenCodeFailure(account, statusCode, body) == openCodeCapacity
}

func openCodeCapacityRetryDelay(headers http.Header, body []byte, now time.Time) (time.Duration, bool) {
	delay := 500 * time.Millisecond
	accept := func(value string, unit time.Duration) bool {
		number, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil && !math.IsInf(number, 0) {
			return true
		}
		if number < 0 || math.IsNaN(number) || math.IsInf(number, 0) || number > float64(openCodeCapacityRetryMaxDelay)/float64(unit) {
			return false
		}
		if hint := time.Duration(number * float64(unit)); hint > delay {
			delay = hint
		}
		return true
	}
	for _, value := range headers.Values("Retry-After") {
		if date, err := http.ParseTime(strings.TrimSpace(value)); err == nil {
			if hint := date.Sub(now); hint > delay {
				delay = hint
			}
			if delay > openCodeCapacityRetryMaxDelay {
				return 0, false
			}
		} else if !accept(value, time.Second) {
			return 0, false
		}
	}
	for _, value := range headers.Values("Retry-After-Ms") {
		if !accept(value, time.Millisecond) {
			return 0, false
		}
	}
	for _, object := range openCodeErrorObjects(body, true) {
		for _, match := range openCodeCapacityRetryHint.FindAllStringSubmatch(openCodeErrorMessage(object), -1) {
			if !accept(match[1], time.Second) {
				return 0, false
			}
		}
	}
	return delay, true
}
