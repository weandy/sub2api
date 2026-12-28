package service

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

// Reasons set on UpstreamFailoverError by the upstream error classifier.
const (
	OpenAIHistoryRejectedReason    GatewayFailureReason = "openai_history_rejected"
	OpenAIContextExceededReason    GatewayFailureReason = "openai_context_length_exceeded"
	OpenAIChannelUnavailableReason GatewayFailureReason = "openai_channel_unavailable"
)

func (e *UpstreamFailoverError) IsOpenAIHistoryRejected() bool {
	return e != nil && e.Reason == OpenAIHistoryRejectedReason
}

func (e *UpstreamFailoverError) IsOpenAIContextExceeded() bool {
	return e != nil && e.Reason == OpenAIContextExceededReason
}

func isOpenAIRejectionReason(reason GatewayFailureReason) bool {
	switch reason {
	case OpenAIHistoryRejectedReason, OpenAIContextExceededReason, OpenAIChannelUnavailableReason:
		return true
	default:
		return false
	}
}

// OpenAIInputCarriesCompaction reports whether the request input contains an
// opaque compaction result produced by an earlier turn.
func OpenAIInputCarriesCompaction(body []byte) bool {
	if !bytes.Contains(body, []byte("compaction")) && !JSONMayEscapePlainASCII(body) {
		return false
	}
	input := parseRawJSONView(body).Get("input")
	if input.IsObject() {
		return isOpenAICompactionHistoryType(input.Get("type").String())
	}
	found := false
	if input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool {
			found = isOpenAICompactionHistoryType(item.Get("type").String())
			return !found
		})
	}
	return found
}

func isOpenAICompactionHistoryType(itemType string) bool {
	switch strings.TrimSpace(itemType) {
	case "compaction", "compaction_summary", "context_compaction":
		return true
	default:
		return false
	}
}

const openAICompactionInputContextKey = "openai_input_carries_compaction"

var openAIUnavailableMarker = regexp.MustCompile(`concurrency limit exceeded|service (?:is )?(?:temporarily|currently) unavailable|` +
	`insufficient (?:(?:user|account) )?balance|\binsufficient_(?:(?:user|account)_)?(?:quota|balance)\b|余额不足|额度不足|配额不足|` +
	`no available (?:channel|account)|无可用(?:渠道|账号)|固定商家当前不可用|` +
	`\b(?:fixed_merchant_unavailable|smart_route_stream_commit_failure|smart_route_all_candidates_failed|server_is_overloaded|slow_down|rate_limit_exceeded|overloaded_error)\b|servers? (?:is|are) (?:currently )?overloaded`)

// A relay that lost contact with its own upstream cannot prove that the
// provider did not run the request.
var openAIOutcomeUnknownMarker = regexp.MustCompile(`time[ _-]?out|timed out|deadline|connection (?:was )?(?:reset|closed|aborted)|broken pipe|unexpected eof|\b(?:504|524)\b|超时|连接(?:中断|重置|断开)`)

// openAIRejectionReason identifies responses which prove that the upstream
// refused the request before running it. status is 200 for a failure event
// inside a stream; the caller must then check that no output preceded it.
func openAIRejectionReason(account *Account, status int, body []byte) GatewayFailureReason {
	if account == nil || !account.IsOpenAI() || len(body) == 0 || openAIErrorHasUsage(body) {
		return ""
	}
	if hit, _, _ := detectOpenAICyberPolicy(body); hit || isClaudeSafeguardForAccount(account, status, body) {
		return ""
	}
	body = openAIErrorDocument(body)
	inStream := status >= 200 && status < 300
	typ, code, param, message := openAIRelayErrorFields(body)
	if (code == openAIHistoryOwnerConflictCode || code == openAIClientHistoryConflictCode) && (inStream || status == http.StatusConflict) {
		return OpenAIHistoryRejectedReason
	}
	if isOpenAIContextRejection(status, body) {
		return OpenAIContextExceededReason
	}
	fields := typ + " " + code + " " + message
	if !gjson.ValidBytes(body) || param != "" || openAIClientRejectionMarker.MatchString(fields) || openAIOutcomeUnknownMarker.MatchString(fields) {
		return ""
	}
	effective := status
	if explicit, ok := openAIStreamExplicitErrorStatus(body); ok {
		if explicit == http.StatusGatewayTimeout || explicit == 524 {
			return ""
		}
		if inStream {
			effective = explicit
		}
	}
	if inStream {
		switch code {
		case "server_is_overloaded", "slow_down", "rate_limit_exceeded", "insufficient_quota",
			"usage_limit_reached", "quota_exceeded", "billing_hard_limit_reached", "invalid_api_key", "token_expired":
			return OpenAIChannelUnavailableReason
		}
	}
	if !account.isOpenAIRelay() {
		return ""
	}
	switch status {
	case http.StatusForbidden, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable:
	case http.StatusNotFound:
		if isOpenAICompatibleModelNotFoundBody(body) {
			return OpenAIChannelUnavailableReason
		}
	default:
		if !inStream {
			return ""
		}
	}
	if code == "server_error" && effective == http.StatusServiceUnavailable {
		return OpenAIChannelUnavailableReason
	}
	if openAIUnavailableMarker.MatchString(fields) || openAIRelayChannelMarker.MatchString(fields) {
		return OpenAIChannelUnavailableReason
	}
	return ""
}

// isOpenAIContextRejection also accepts the Anthropic wording, which native
// Messages upstreams use. Error pages are not evidence about the prompt.
func isOpenAIContextRejection(status int, body []byte) bool {
	if status >= http.StatusInternalServerError && !gjson.ValidBytes(openAIErrorDocument(body)) {
		return false
	}
	_, code, _, message := openAIRelayErrorFields(body)
	switch code {
	case "", "invalid_request_error", "upstream_error", "bad_response_status_code":
		if strings.Contains(message, "prompt is too long") {
			return true
		}
	}
	return isOpenAIContextWindowError(message, body)
}

func openAIErrorHasUsage(body []byte) bool {
	usage, ok := extractOpenAIUsageFromJSONBytes(body)
	return ok && openAIUsageHasTokens(&usage)
}

// openAIStreamRejectionReason classifies a failure event of the current
// attempt. Output or usage seen earlier proves that the turn did run.
func openAIStreamRejectionReason(c *gin.Context, account *Account, payload []byte) GatewayFailureReason {
	if sawProvisionalRelayError(c) || isolatedStreamStatus(account, payload) != 0 {
		return ""
	}
	if observer := upstreamResponseModelObserverFromContext(c); observer != nil && observer.meter.ran() {
		return ""
	}
	if openAIRejectsCompactionHistory(c, account, http.StatusBadRequest, payload) {
		return OpenAIHistoryRejectedReason
	}
	return openAIRejectionReason(account, http.StatusOK, payload)
}

// Only the channel that produced a compaction item may be able to decrypt it.
// Dropping the item would silently lose the conversation, so try another one.
func openAIRejectsCompactionHistory(c *gin.Context, account *Account, status int, body []byte) bool {
	if c == nil || !c.GetBool(openAICompactionInputContextKey) || account == nil || !account.IsOpenAI() {
		return false
	}
	if openAIErrorHasUsage(body) {
		return false
	}
	if isOpenAIAccountBoundHistoryError(status, body) {
		return true
	}
	message := extractOpenAISSEErrorMessage(body)
	return isOpenAIInvalidEncryptedContentError(status, message, openAIStreamFailedEventPassthroughBody(body, message))
}

// openAIStreamEventShouldFailover adds the proven rejections to the generic
// classification of an "error" or "response.failed" event.
func openAIStreamEventShouldFailover(c *gin.Context, account *Account, eventType string, payload []byte, message string) bool {
	// Wait for an authoritative terminal (possibly carrying paid usage).
	if sawProvisionalRelayError(c) || isolatedStreamStatus(account, payload) != 0 {
		return false
	}
	if openAIStreamRejectionReason(c, account, payload) != "" {
		return true
	}
	if strings.TrimSpace(eventType) == "error" {
		return openAIStreamErrorEventShouldFailover(payload, message)
	}
	return openAIStreamFailedEventShouldFailover(payload, message)
}

// rejectedOpenAIRequestFailover handles HTTP errors that depend on the request
// rather than on the account: they never change account health.
func (s *OpenAIGatewayService) rejectedOpenAIRequestFailover(c *gin.Context, account *Account, resp *http.Response, body []byte, passthrough bool) *UpstreamFailoverError {
	if c == nil || IsResponseCommitted(c) {
		return nil
	}
	reason := openAIRejectionReason(account, resp.StatusCode, body)
	if openAIRejectsCompactionHistory(c, account, resp.StatusCode, body) {
		reason = OpenAIHistoryRejectedReason
	}
	if reason != OpenAIHistoryRejectedReason && reason != OpenAIContextExceededReason {
		return nil
	}
	message := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(body)))
	detail := ""
	if s != nil && s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		detail = truncateString(string(body), maxBytes)
	}
	setOpsUpstreamError(c, resp.StatusCode, message, detail)
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: resp.StatusCode,
		UpstreamRequestID:  resp.Header.Get("x-request-id"),
		Passthrough:        passthrough,
		Kind:               "failover",
		Reason:             string(reason),
		Message:            message,
		Detail:             detail,
	})
	return newOpenAIRequestRejection(reason, resp.StatusCode, resp.Header, body)
}

func markOpenAIChannelUnavailable(failover *UpstreamFailoverError, reason GatewayFailureReason) {
	if reason == OpenAIChannelUnavailableReason && failover.Reason == "" {
		failover.Reason = reason
	}
}

// openAIErrorBodyFailover handles an error document delivered with HTTP 200.
func (s *OpenAIGatewayService) openAIErrorBodyFailover(c *gin.Context, resp *http.Response, account *Account, body []byte) *UpstreamFailoverError {
	if IsResponseCommitted(c) || openAIStreamRejectionReason(c, account, body) == "" {
		return nil
	}
	return s.newOpenAIStreamFailoverErrorWithModel(c, account, c.GetBool("openai_passthrough"), resp.Header.Get("x-request-id"), body, extractOpenAISSEErrorMessage(body), "", resp.Header)
}

// failOverOrRejectOpenAIErrorBody is rejectOpenAIErrorBody for callers whose
// error is consumed by a failover loop.
func (s *OpenAIGatewayService) failOverOrRejectOpenAIErrorBody(c *gin.Context, resp *http.Response, account *Account, body []byte) error {
	if failoverErr := s.openAIErrorBodyFailover(c, resp, account, body); failoverErr != nil {
		return failoverErr
	}
	return s.rejectOpenAIErrorBody(c, resp, account, body)
}

func newOpenAIRequestRejection(reason GatewayFailureReason, status int, headers http.Header, body []byte) *UpstreamFailoverError {
	failover := &UpstreamFailoverError{
		StatusCode:        status,
		ResponseBody:      body,
		ResponseHeaders:   headers.Clone(),
		Scope:             GatewayFailureScopeRequest,
		Reason:            reason,
		NextAccountAction: NextAccountRetry,
	}
	if reason == OpenAIContextExceededReason {
		failover.ClientStatusCode = http.StatusBadRequest
		failover.ClientMessage = openAIContextMessage
	}
	return failover
}

// buildOpenAIContextFailedEvent returns the only WebSocket event by which Codex
// recognizes an oversized prompt.
func buildOpenAIContextFailedEvent(model string) []byte {
	source, _ := json.Marshal(gin.H{"error": openAIPublicError{Type: openAIUpstreamClientErrorFallbackType, Code: "context_length_exceeded", Message: openAIContextMessage}})
	return buildOpenAIWSHTTPBridgeFailedEvent("resp_"+strings.ReplaceAll(uuid.NewString(), "-", ""), model, 0, source, "")
}
