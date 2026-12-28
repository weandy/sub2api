package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	OpenAIRelayUnknown400Reason      GatewayFailureReason = "relay_unknown_400"
	OpenAIRelaySessionConflictReason GatewayFailureReason = "relay_session_conflict"
	OpenAIRouteCircuitOpenReason     GatewayFailureReason = "route_circuit_open"
)

// These failures can exclude the current route without establishing a
// credential failure. Replay is separately authorized by the purchase guard.
func (r GatewayFailureReason) isolatesRelayAttempt() bool {
	switch r {
	case OpenAIRequestFilteredReason, OpenAIRelayUnknown400Reason, OpenAIRelaySessionConflictReason, OpenAIRouteCircuitOpenReason:
		return true
	}
	return false
}

func (e *UpstreamFailoverError) IsRelay400() bool {
	return e != nil && (e.Reason == OpenAIRelayOperationalReason ||
		e.Reason == OpenAIRelayUnknown400Reason || e.Reason == OpenAIRelaySessionConflictReason)
}

// Keep provider formatting here. A retry hint by itself says nothing about
// which upstream resource failed. Never match prompts echoed outside error.
func isolatedRelayReason(account *Account, status int, body []byte) GatewayFailureReason {
	if account == nil || !account.isOpenAIRelay() || (status != http.StatusBadRequest && status != http.StatusServiceUnavailable) {
		return ""
	}
	doc := openAIErrorDocument(body)
	typ, code, param, message := openAIRelayErrorFields(doc)
	if param != "" || isOpenAIUpstreamAccessStateError("", doc) || isUpstreamBalanceExhaustedBody(doc) {
		return ""
	}
	if status == http.StatusServiceUnavailable {
		if code == "subscription_route_circuit_blocked" && gjson.ValidBytes(doc) {
			return OpenAIRouteCircuitOpenReason
		}
		return ""
	}
	if !isOpenAIRelayOperational400(status, doc) {
		return ""
	}
	fields := typ + " " + code + " " + message
	if openAIRelayChannelMarker.MatchString(fields) || openAIUnavailableMarker.MatchString(fields) ||
		strings.Contains(fields, "insufficient_user_quota") || strings.Contains(fields, "令牌额度") ||
		isOpenAIStreamNonClientProviderCode(code) || isOpenAIStreamNonClientProviderCode(typ) ||
		isOpenAICompatibleModelNotFoundBody(doc) || isNoAvailableAccountsBody(doc) {
		return ""
	}
	if code == "codex_session_identity_conflict" || strings.Contains(message, "会话标识、来源或请求类型字段存在冲突") {
		return OpenAIRelaySessionConflictReason
	}
	return OpenAIRelayUnknown400Reason
}

func isolatedStreamStatus(account *Account, payload []byte) int {
	if account == nil || !account.isOpenAIRelay() {
		return 0
	}
	status := openAIStreamUpstreamErrorStatus(payload)
	if status == 0 && openAIStreamFailedEventErrorCode(payload) == "subscription_route_circuit_blocked" {
		status = http.StatusServiceUnavailable
	}
	if isolatedRelayReason(account, status, payload) != "" {
		return status
	}
	return 0
}

// Match operator rules only on the provider's error fields. Never include
// the request, echoed instructions, output, metadata or embedded headers.
func relayRuleBody(payload []byte) []byte {
	typ, code, param, message := openAIRelayErrorFields(payload)
	fields := map[string]string{}
	for name, value := range map[string]string{"type": typ, "code": code, "param": param, "message": message} {
		if value != "" {
			fields[name] = truncateString(sanitizeUpstreamErrorMessage(value), 2048)
		}
	}
	raw, _ := json.Marshal(map[string]any{"error": fields})
	return raw
}

const (
	relayMaxPendingFrames = 16
	relayMaxPendingBytes  = 256 << 10
)

// Bound the extra SSE frames read after a bare error. Apply the limit
// between events so a terminal frame's usage is never cut in half.
type relayPendingBudget struct {
	frames, bytes int
}

func (b *relayPendingBudget) exhausted(line string) bool {
	b.bytes += len(line)
	if line == "" {
		b.frames++
	}
	return b.frames > relayMaxPendingFrames || b.bytes > relayMaxPendingBytes && line == ""
}

// Read only within the current turn. A bare relay error is provisional.
// On timeout or EOF, return it through the existing terminal error path.
func resolveRelayWSError(c *gin.Context, account *Account, payload []byte, read func(time.Duration) ([]byte, error)) []byte {
	if len(payload) > 64<<10 || gjson.GetBytes(payload, "type").String() != "error" ||
		isolatedStreamStatus(account, payload) == 0 || openAIErrorHasUsage(payload) {
		return payload
	}
	markProvisionalRelayError(c)
	deadline := time.Now().Add(time.Second)
	remaining := relayMaxPendingBytes
	for i := 0; i < relayMaxPendingFrames; i++ {
		timeout := time.Until(deadline)
		if timeout <= 0 {
			break
		}
		next, err := read(timeout)
		if err != nil {
			break
		}
		kind := gjson.GetBytes(next, "type").String()
		if kind != "keepalive" && kind != "ping" {
			return next
		}
		remaining -= len(next)
		if remaining <= 0 {
			break
		}
	}
	return payload
}

// A failed upgrade has no inference send. Keep it out of the send sequence
// and leave the transport's existing client error mapping in place.
func (s *OpenAIGatewayService) recordIsolatedOpenAIUpgrade(c *gin.Context, account *Account, err error) bool {
	var dial *openAIWSDialError
	if c == nil || !errors.As(err, &dial) || dial == nil {
		return false
	}
	reason := isolatedRelayReason(account, dial.StatusCode, dial.ResponseBody)
	if account == nil {
		return false
	}
	headers := opsSnapshotHeaders(account, dial.ResponseHeaders)
	snapshot := s.opsErrorSnapshot(c, account, headers, dial.ResponseBody, true)
	scope := ""
	if snapshot != nil {
		headers = snapshot.Headers
	}
	if reason != "" {
		c.Set(opsIsolatedUpgradeKey, true)
		scope = string(GatewayFailureScopeRequest)
	} else if snapshot == nil || dial.StatusCode < 400 {
		return false
	}
	proxyID, proxyName := opsUpstreamWSProxyAttribution(account)
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		Platform: account.Platform, AccountID: account.ID, AccountName: account.Name, ProxyID: proxyID, ProxyName: proxyName,
		Stage: "ws_upgrade", Kind: "ws_error", UpstreamStatusCode: dial.StatusCode,
		UpstreamRequestID: headers["X-Request-Id"], Snapshot: snapshot,
		Scope: scope, Reason: string(reason), Message: "Upstream WebSocket upgrade rejected",
	})
	return reason != ""
}

// Native WS paths can relay an error directly, bypassing HTTP failover.
func (s *OpenAIGatewayService) recordIsolatedOpenAIFrame(c *gin.Context, account *Account, payload []byte, requestID string) {
	if isolatedStreamStatus(account, payload) == 0 || IsolatedOpenAIAttempt(c) {
		if GatewayResponseIsError(payload) {
			s.captureOpsFrame(c, account, payload, requestID, "")
		}
		return
	}
	s.recordOpenAIStreamUpstreamError(c, account, c != nil && c.GetBool("openai_passthrough"), requestID, "stream_error", payload, extractOpenAISSEErrorMessage(payload))
}

// The same envelopes can prove execution, report usage or veto replay.
var openAIResponseEnvelopes = [...]string{"", "response", "data", "data.response", "error", "response.error", "error.response", "error.error"}

func uncertainRelayOutcome(body []byte) bool {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return false
	}
	if !gjson.ValidBytes(body) {
		if bodyHasSSEFraming(body) {
			return true
		}
		return body[0] == '{' || body[0] == '[' || openAIOutcomeUnknownMarker.Match(bytes.ToLower(body))
	}
	root := gjson.ParseBytes(body)
	// The envelope and its nested error can disagree. Any timeout wins.
	for _, path := range openAIResponseEnvelopes {
		obj := root
		if path != "" {
			obj = root.Get(path)
		}
		if obj.Type == gjson.String && openAIOutcomeUnknownMarker.MatchString(strings.ToLower(obj.String())) {
			return true
		}
		if !obj.IsObject() {
			continue
		}
		for _, key := range []string{"status", "status_code", "code", "type", "message"} {
			field := obj.Get(key)
			if field.Type == gjson.Number && (field.Int() == 504 || field.Int() == 524) {
				return true
			}
			if field.Type == gjson.String && openAIOutcomeUnknownMarker.MatchString(strings.ToLower(field.String())) {
				return true
			}
		}
	}
	return false
}
