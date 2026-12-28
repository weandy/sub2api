package service

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	openAIUpstreamClientErrorFallbackType    = "invalid_request_error"
	openAIUpstreamClientErrorFallbackMessage = "Invalid request."
	openAIPolicyMessage                      = "Request blocked by content policy."
	openAIContextMessage                     = "Your input exceeds the context window of this model. Please adjust your input and try again."
	// Anthropic clients recognize an oversized prompt only by this wording.
	anthropicContextMessage            = "prompt is too long: " + openAIContextMessage
	openAIServiceErrorMessage          = "Service temporarily unavailable. Please try again later."
	openAIHistoryOwnerConflictCode     = "encrypted_agent_recovery_owner_conflict"
	openAIClientHistoryConflictCode    = "conversation_conflict"
	openAIClientHistoryConflictMessage = "This conversation cannot continue safely. Start a new conversation with a summary and keep completed results. Do not repeat completed actions."
)

// Public errors are built from protocol constants. Free-form upstream text is
// only used for classification and diagnostics, never interpolated into a reply.
type openAIPublicError struct {
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
	Param   string `json:"param,omitempty"`
	Message string `json:"message"`
}

var openAIPrivateErrorMarker = regexp.MustCompile(`(?i)渠道|余额|配额|分组|倍率|中转|供应商|额度|令牌|` +
	`new[ _-]?api|one[ _-]?api|channel|quota|balance|provider|proxy|https?://|[a-z0-9-]+\.[a-z]{2,}\b`)
var openAIPublicParam = regexp.MustCompile(`^(?:input|messages|tools|functions|model|prompt|instructions|temperature|top_p|max_tokens|` +
	`max_completion_tokens|max_output_tokens|stream|stream_options|reasoning|reasoning_effort|text|response_format|` +
	`tool_choice|parallel_tool_calls|previous_response_id|metadata|store|stop|n|seed|` +
	`frequency_penalty|presence_penalty|logprobs|top_logprobs|user|size|quality|image|mask)` +
	`(?:\[[0-9]{1,5}\]|\.(?:[0-9]{1,5}|content|role|type|text|tools|function|name|parameters|arguments|` +
	`tool_calls|image_url|url|format|schema|properties|items|effort|summary|strict|description|include_usage))*$`)

var openAIRateLimitError = openAIPublicError{Type: "rate_limit_error", Code: "rate_limit_exceeded", Message: "Rate limit exceeded. Please try again later."}

func isOpenAIHistoryOwnerConflict(status int, body []byte) bool {
	if status != http.StatusConflict {
		return false
	}
	_, code, _, _ := openAIRelayErrorFields(body)
	return code == openAIHistoryOwnerConflictCode
}

func markOpenAIHistoryOwnerConflict(c *gin.Context) {
	MarkOpsRequestScopedError(c, openAIUpstreamClientErrorFallbackType)
	if c != nil && !StopOpenAICompactSSEKeepaliveCommitted(c) && !c.Writer.Written() {
		c.Set(openAIClientHistoryConflictCode, true)
		c.Header("Retry-After", "")
		c.Header("X-Should-Retry", "false")
	}
}

const openAIAdminFailureMessageKey = "openai_admin_failure_message"

func PublicGatewayError(c *gin.Context, status int, body []byte) openAIPublicError {
	if status == http.StatusConflict && c.GetBool(openAIClientHistoryConflictCode) {
		return openAIPublicError{Type: openAIUpstreamClientErrorFallbackType, Code: openAIClientHistoryConflictCode, Message: openAIClientHistoryConflictMessage}
	}
	public := publicOpenAIError(body, status)
	if message := c.GetString(openAIAdminFailureMessageKey); message != "" &&
		(gjson.GetBytes(body, "response.error.message").String() == message || gjson.GetBytes(body, "error.message").String() == message) {
		public.Message = message
	}
	if public.Code == "context_length_exceeded" && c.Request != nil && strings.Contains(c.Request.URL.Path, "/messages") {
		public.Message = anthropicContextMessage
	}
	return public
}

func publicOpenAIError(body []byte, status int) openAIPublicError {
	_, errorCode, _, _ := openAIRelayErrorFields(body)
	if errorCode == openAIClientHistoryConflictCode || isOpenAIHistoryOwnerConflict(status, body) {
		return openAIPublicError{
			Type:    openAIUpstreamClientErrorFallbackType,
			Code:    openAIClientHistoryConflictCode,
			Message: openAIClientHistoryConflictMessage,
		}
	}
	if isOpenAIContextRejection(status, body) {
		_, _, param, _ := openAIRelayErrorFields(body)
		if !isOpenAIPublicParam(param) {
			param = ""
		}
		return openAIPublicError{Type: openAIUpstreamClientErrorFallbackType, Code: "context_length_exceeded", Param: param, Message: openAIContextMessage}
	}
	fallback := openAIPublicError{Type: "server_error", Code: "server_error", Message: openAIServiceErrorMessage}
	if status == http.StatusTooManyRequests {
		return openAIRateLimitError
	}
	if status == http.StatusBadRequest {
		fallback = openAIPublicError{Type: openAIUpstreamClientErrorFallbackType, Message: openAIUpstreamClientErrorFallbackMessage}
	}
	root := gjson.ParseBytes(openAIErrorDocument(body))
	e := root.Get("response.error")
	if !e.IsObject() {
		e = root.Get("error")
	}
	if !e.IsObject() {
		e = root
	}
	typ, code, param := e.Get("type").String(), e.Get("code").String(), e.Get("param").String()
	if openAIPrivateErrorMarker.MatchString(e.Get("message").String()) || (param != "" && !isOpenAIPublicParam(param)) {
		return fallback
	}
	switch typ {
	case "safety_error", "content_policy_violation":
		return openAIPublicError{Type: "invalid_request_error", Code: "content_policy_violation", Message: openAIPolicyMessage}
	case "", "error", "invalid_request_error", "invalid_prompt", "server_error", "rate_limit_error", "api_error", "upstream_error", "image_generation_user_error":
	default:
		return fallback
	}
	out := openAIPublicError{Type: "invalid_request_error", Code: code, Param: param, Message: openAIUpstreamClientErrorFallbackMessage}
	switch code {
	case "request_filtered":
		return openAIPublicError{Type: "invalid_request_error", Code: code, Message: "Request filtered by the upstream gateway"}
	case OpenAIUpstreamStreamTruncatedCode:
		return openAIPublicError{Type: "upstream_error", Code: code, Message: "Upstream response stream ended before completion"}
	case OpenAIUpstreamHTTP2StreamErrorCode:
		return openAIPublicError{Type: "upstream_error", Code: code, Message: "Upstream HTTP/2 stream failed"}
	case OpenAIUpstreamStreamReadErrorCode:
		return openAIPublicError{Type: "upstream_error", Code: code, Message: "Upstream response stream was interrupted"}
	case "new_sensitive":
		out.Code, out.Message = "content_policy_violation", openAIPolicyMessage
	case "content_policy", "moderation_blocked", "content_policy_violation", "misalignment_policy_violation", "content_filter", "cyber_policy", "invalid_prompt":
		out.Message = openAIPolicyMessage
	case "invalid_encrypted_content", "thinking_signature_invalid":
		out.Message = "Invalid encrypted content."
	case "invalid_function_parameters":
		out.Message = "Invalid function parameters."
	case "missing_required_parameter":
		out.Message = "Missing required parameter."
	case "unsupported_parameter", "unsupported_value", "invalid_value", "invalid_type", "invalid_parameter", "invalid_request_error", "unknown_parameter", "invalid_json", "invalid_image", "invalid_image_url", "invalid_tool_calls", "string_too_long", "array_above_max_length", "previous_response_not_found":
		out.Message = "Invalid request parameter."
	case "response_too_large":
		return openAIPublicError{Type: "server_error", Code: code, Message: "Response exceeded the size limit."}
	case "server_is_overloaded", "SERVER_IS_OVERLOADED", "slow_down":
		return openAIPublicError{Type: "server_error", Code: "server_error", Message: openAIServiceErrorMessage}
	case "rate_limit_exceeded":
		return openAIRateLimitError
	case "", "upstream_error":
		if isOpenAIUpstreamCapacityShedEvent(body) || isOpenAITransientProcessingError(http.StatusBadRequest, e.Get("message").String(), nil) {
			return openAIPublicError{Type: "server_error", Code: "server_error", Message: openAIServiceErrorMessage}
		}
		out.Code = ""
		if code != "" || (typ != "invalid_request_error" && typ != "invalid_prompt") {
			return fallback
		}
	default:
		return fallback
	}
	return out
}

func isOpenAIPublicParam(param string) bool {
	return len(param) <= openAIPassthroughClientErrorFieldMaxBytes && openAIPublicParam.MatchString(param)
}

// openAIPublicErrorStatus restores the status clients expect for an oversized
// prompt; Codex compacts only on HTTP 400 with this code.
func openAIPublicErrorStatus(status int, public openAIPublicError) int {
	if public.Code == "context_length_exceeded" {
		return http.StatusBadRequest
	}
	return status
}

// openAIErrorDocument returns the JSON document carrying the error of an SSE
// body, nil when it has none, and any other body unchanged. A truncated JSON
// body yields nil as well: its text may be an echo of the request.
func openAIErrorDocument(body []byte) []byte {
	if gjson.ValidBytes(body) {
		return body
	}
	if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		return nil
	}
	if !bodyHasSSEFraming(body) {
		return body
	}
	var doc []byte
	forEachOpenAISSEFrame(string(body), func(event string, data []byte) {
		if doc == nil && (event == "response.failed" || event == "error" || gjson.GetBytes(data, "error").IsObject()) {
			doc = data
		}
	})
	return doc
}

// Inspect only the error envelope. Request echoes may contain relay markers
// in model names, prompts or arbitrary metadata.
func openAIRelayErrorFields(body []byte) (typ, code, param, message string) {
	body = openAIErrorDocument(body)
	if !gjson.ValidBytes(body) {
		return "", "", "", strings.ToLower(string(body))
	}
	root := gjson.ParseBytes(body)
	e := root.Get("response.error")
	if e.Type == gjson.Null {
		e = root.Get("error")
	}
	if e.Type == gjson.Null {
		e = root
	}
	if e.Type == gjson.String {
		return "", strings.ToLower(strings.TrimSpace(root.Get("code").String())), "", strings.ToLower(e.String())
	}
	field := func(key string) string {
		v := e.Get(key)
		if v.Type != gjson.String {
			return ""
		}
		return strings.ToLower(strings.TrimSpace(v.String()))
	}
	return field("type"), field("code"), field("param"), field("message")
}

var openAIRelayChannelMarker = regexp.MustCompile(`\b(no_available_channel|channel_not_found|channel_unavailable|service_unavailable)\b|无可用渠道|当前分组上游负载|渠道不可用`)
var openAIRelayOperationMarker = regexp.MustCompile(`\b(new_api_error|one_api_error|insufficient_user_quota|distributor|upstream_error|codex_session_identity_conflict)\b|\bbad response status code 400\b|余额不足|额度不足|配额不足|令牌额度|会话标识、来源或请求类型字段存在冲突`)
var openAIClientRejectionMarker = regexp.MustCompile(`context_length_exceeded|context_too_large|content[ _-]?(policy|filter)|safety|moderation|cyber_policy|misalignment_policy|new_sensitive|` +
	`invalid_(prompt|image|json|function|tool|encrypted)|thinking_signature_invalid|previous_response_not_found|string_too_long|array_above_max_length|` +
	`(?:invalid|unsupported|unknown|missing|required|unrecognized)[ _-](?:required[ _-])?(?:parameter|argument|value|type|field)|参数错误|无效参数|内容安全`)

func isOpenAIRelayChannelRejection(body []byte) bool {
	typ, code, param, message := openAIRelayErrorFields(body)
	fields := typ + " " + code + " " + message
	return param == "" && !openAIClientRejectionMarker.MatchString(fields) && openAIRelayChannelMarker.MatchString(fields)
}

func isOpenAIRelayOperational400(status int, body []byte) bool {
	if status != http.StatusBadRequest {
		return false
	}
	typ, code, param, message := openAIRelayErrorFields(body)
	fields := typ + " " + code + " " + message
	if code == "request_filtered" || strings.Contains(message, "request_filtered") || isOpenAIAccountBoundHistoryError(status, body) {
		return false
	}
	if param != "" || openAIClientRejectionMarker.MatchString(fields) || isOpenAIContextWindowError(message, body) {
		return false
	}
	return openAIRelayChannelMarker.MatchString(fields) || openAIRelayOperationMarker.MatchString(fields)
}

// The status-only fallback runs after account-specific operational errors.
func isOpenAIDeterministicClientError(statusCode int) bool {
	return statusCode == http.StatusBadRequest
}

func writeOpenAIContextLengthExceededError(c *gin.Context, statusCode int, _ string) {
	if isOpenAISSEStreamCommitted(c) {
		MarkResponseCommitted(c)
		writeOpenAICompactSSERequestScopedFailureEvent(c, statusCode, "invalid_request_error", "context_length_exceeded", openAIContextMessage)
		return
	}
	c.JSON(statusCode, gin.H{"error": openAIPublicError{Type: "invalid_request_error", Code: "context_length_exceeded", Message: openAIContextMessage}})
}

func writeOpenAIUpstreamClientError(c *gin.Context, statusCode int, body []byte, _ string) {
	public := publicOpenAIError(body, statusCode)
	if isOpenAISSEStreamCommitted(c) {
		MarkResponseCommitted(c)
		writeOpenAICompactSSERequestScopedFailureEvent(c, openAIPublicErrorStatus(statusCode, public), public.Type, public.Code, public.Message)
		return
	}
	c.JSON(openAIPublicErrorStatus(statusCode, public), gin.H{"error": public})
}

// WriteOpenAIUpstreamClientError writes a normalized Responses error after
// failover. Once keepalives have committed the stream it ends with
// response.failed instead.
func WriteOpenAIUpstreamClientError(c *gin.Context, statusCode int, body []byte, _ string) {
	if isOpenAIHistoryOwnerConflict(statusCode, body) {
		markOpenAIHistoryOwnerConflict(c)
	}
	public := publicOpenAIError(body, statusCode)
	statusCode = openAIPublicErrorStatus(statusCode, public)
	if StopOpenAICompactSSEKeepaliveCommitted(c) || c.Writer.Written() {
		writeOpenAICompactSSEFailureWithCode(c, statusCode, public.Code, public.Message)
		return
	}
	writeOpenAIPassthroughStructuredErrorEnvelope(c, statusCode, nil, body)
}

func extractOpenAISSETerminalStringField(account *Account, payload []byte, paths ...string) string {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return ""
	}
	for _, path := range paths {
		res := gjson.GetBytes(payload, path)
		if res.Type != gjson.String {
			continue
		}
		field := sanitizeOpenAIPassthroughClientErrorText(account, res.Str)
		if field == "" || len(field) > openAIPassthroughClientErrorFieldMaxBytes {
			continue
		}
		return field
	}
	return ""
}

// extractOpenAISSETerminalErrorFields reads scalar type, code, and param fields
// from an SSE response.failed or bare error payload. Top-level "type" is excluded
// because it carries the SSE event discriminator rather than the error category.
func extractOpenAISSETerminalErrorFields(account *Account, payload []byte) (errType, code, param string) {
	errType = extractOpenAISSETerminalStringField(account, payload, "response.error.type", "error.type")
	code = extractOpenAISSETerminalStringField(account, payload, "response.error.code", "error.code", "code")
	param = extractOpenAISSETerminalStringField(account, payload, "response.error.param", "error.param", "param")
	return errType, code, param
}

func isOpenAIStreamDeterministicClientErrorCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "invalid_request",
		"invalid_request_error",
		"bad_request_error",
		"invalid_argument",
		"invalid_value",
		"invalid_type",
		"invalid_prompt",
		"invalid_json_schema",
		"invalid_encrypted_content",
		"invalid_image",
		"invalid_image_format",
		"invalid_image_url",
		"invalid_base64_image",
		"invalid_file",
		"missing_required_parameter",
		"unknown_parameter",
		"unsupported_value",
		"unsupported_parameter",
		"context_length_exceeded",
		"context_too_large",
		"string_above_max_length",
		"integer_below_min_value",
		"array_above_max_length",
		"previous_response_not_found",
		"thinking_signature_invalid",
		"cyber_policy",
		"content_policy_violation":
		return true
	default:
		return false
	}
}

func openAIStreamExplicitErrorStatus(payload []byte) (int, bool) {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return 0, false
	}
	for _, path := range openAIStreamErrorStatusPaths {
		res := gjson.GetBytes(payload, path)
		if res.Type == gjson.Number {
			status := int(res.Int())
			if status >= http.StatusBadRequest && status <= 599 {
				return status, true
			}
		}
	}
	return 0, false
}

func isOpenAIStreamNonClientProviderCode(lowerCode string) bool {
	switch lowerCode {
	case "insufficient_quota",
		"billing_hard_limit_reached",
		"usage_limit_reached",
		"quota_exceeded",
		"rate_limit_exceeded",
		"rate_limit_error",
		"model_not_found",
		"model_not_available",
		"unsupported_model",
		"model_not_supported",
		"authentication_error",
		"permission_error",
		"permission_denied",
		"invalid_api_key",
		"token_expired",
		"token_revoked":
		return true
	default:
		return false
	}
}

func isOpenAIStreamGenericServerCodeOrType(lower string) bool {
	switch lower {
	case "server_error",
		"internal_server_error",
		"internal_error",
		"upstream_error",
		"service_unavailable",
		"overloaded_error",
		"api_error":
		return true
	default:
		return false
	}
}

func hasOpenAIStreamProviderOrAuthErrorMarker(combinedLower string) bool {
	if combinedLower == "" {
		return false
	}
	for _, marker := range []string{
		"insufficient_quota",
		"billing_hard_limit",
		"usage_limit",
		"quota_exceeded",
		"rate_limit",
		"model_not_found",
		"model not found",
		"model is not supported",
		"unknown model",
		"unknown provider for model",
		"unauthorized",
		"authentication",
		"invalid_api_key",
		"token_expired",
		"token expired",
		"token_revoked",
		"access denied",
		"forbidden",
		"permission_error",
		"permission_denied",
	} {
		if strings.Contains(combinedLower, marker) {
			return true
		}
	}
	return false
}

func hasOpenAIStreamTransientRetryMarker(combinedLower string) bool {
	if combinedLower == "" {
		return false
	}
	return strings.Contains(combinedLower, "temporary") ||
		strings.Contains(combinedLower, "try again") ||
		strings.Contains(combinedLower, "please retry")
}

// isOpenAIStreamDeterministicClientError reports whether an SSE error or
// response.failed frame represents a deterministic HTTP 400 client request
// failure. Explicit non-400 statuses, transient/retryable failures, capacity
// shedding, rate/billing/quota limits, model availability errors, and
// credential/access errors take precedence and return false.
func isOpenAIStreamDeterministicClientError(payload []byte, message string) bool {
	if isOpenAIRelayOperational400(http.StatusBadRequest, payload) {
		return false
	}
	if explicitStatus, ok := openAIStreamExplicitErrorStatus(payload); ok && explicitStatus != http.StatusBadRequest {
		return false
	}
	if isOpenAITransientProcessingError(http.StatusBadRequest, message, payload) ||
		isOpenAIUpstreamCapacityShedEvent(payload) ||
		isOpenAIUpstreamAccessStateError(message, payload) ||
		openAIStreamCredentialAuthFailure(payload) {
		return false
	}
	switch openAIStreamFailureStatus(payload, message) {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable, 529:
		return false
	}
	errType, code, _ := extractOpenAISSETerminalErrorFields(nil, payload)
	lowerType := strings.ToLower(errType)
	lowerCode := strings.ToLower(code)
	if isOpenAIStreamNonClientProviderCode(lowerCode) || isOpenAIStreamNonClientProviderCode(lowerType) {
		return false
	}
	combinedLower := strings.ToLower(strings.TrimSpace(message + " " + lowerCode + " " + lowerType))
	if hasOpenAIStreamProviderOrAuthErrorMarker(combinedLower) {
		return false
	}
	if isOpenAIContextWindowError(message, payload) {
		return true
	}
	if hit, _, _ := detectOpenAICyberPolicy(payload); hit {
		return true
	}
	if hasOpenAIStreamTransientRetryMarker(combinedLower) {
		return false
	}
	if isOpenAIStreamGenericServerCodeOrType(lowerCode) || isOpenAIStreamGenericServerCodeOrType(lowerType) {
		return false
	}
	if strings.Contains(lowerType, "invalid_request") ||
		lowerType == "bad_request_error" ||
		lowerType == "content_policy_violation" {
		return true
	}
	if isOpenAIStreamDeterministicClientErrorCode(lowerCode) {
		return true
	}
	explicitStatus, hasExplicit := openAIStreamExplicitErrorStatus(payload)
	return hasExplicit && explicitStatus == http.StatusBadRequest && lowerType == "" && lowerCode == ""
}
