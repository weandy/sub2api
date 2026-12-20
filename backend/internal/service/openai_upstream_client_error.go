package service

import (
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
	openAIServiceErrorMessage                = "Service temporarily unavailable. Please try again later."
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

func publicOpenAIError(body []byte, status int) openAIPublicError {
	fallback := openAIPublicError{Type: "server_error", Code: "server_error", Message: openAIServiceErrorMessage}
	if status == http.StatusTooManyRequests {
		return openAIRateLimitError
	}
	if status == http.StatusBadRequest {
		fallback = openAIPublicError{Type: openAIUpstreamClientErrorFallbackType, Message: openAIUpstreamClientErrorFallbackMessage}
	}
	root := gjson.ParseBytes(body)
	e := root.Get("response.error")
	if !e.IsObject() {
		e = root.Get("error")
	}
	if !e.IsObject() {
		e = root
	}
	typ, code, param := e.Get("type").String(), e.Get("code").String(), e.Get("param").String()
	if openAIPrivateErrorMarker.MatchString(e.Get("message").String()) || len(param) > openAIPassthroughClientErrorFieldMaxBytes || (param != "" && !openAIPublicParam.MatchString(param)) {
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
	case "context_length_exceeded", "context_too_large":
		out.Code, out.Message = "context_length_exceeded", openAIContextMessage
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
		if isOpenAIContextWindowError(e.Get("message").String(), nil) {
			out.Code, out.Message = "context_length_exceeded", openAIContextMessage
		} else if code != "" || (typ != "invalid_request_error" && typ != "invalid_prompt") {
			return fallback
		}
	default:
		return fallback
	}
	return out
}

// Inspect only the error envelope. Request echoes may contain relay markers
// in model names, prompts or arbitrary metadata.
func openAIRelayErrorFields(body []byte) (typ, code, param, message string) {
	if !gjson.ValidBytes(body) {
		return "", "", "", strings.ToLower(string(body))
	}
	root := gjson.ParseBytes(body)
	e := root.Get("response.error")
	if !e.Exists() {
		e = root.Get("error")
	}
	if !e.Exists() {
		e = root
	}
	if e.Type == gjson.String {
		return "", "", "", strings.ToLower(e.String())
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
var openAIRelayOperationMarker = regexp.MustCompile(`\b(new_api_error|one_api_error|insufficient_user_quota|distributor|upstream_error)\b|余额不足|额度不足|配额不足|令牌额度`)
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
	c.JSON(statusCode, gin.H{"error": openAIPublicError{Type: "invalid_request_error", Code: "context_length_exceeded", Message: openAIContextMessage}})
}

func writeOpenAIUpstreamClientError(c *gin.Context, statusCode int, body []byte, _ string) {
	c.JSON(statusCode, gin.H{"error": publicOpenAIError(body, statusCode)})
}

// WriteOpenAIUpstreamClientError writes a normalized client error after failover.
func WriteOpenAIUpstreamClientError(c *gin.Context, statusCode int, body []byte, upstreamMsg string) {
	writeOpenAIUpstreamClientError(c, statusCode, body, upstreamMsg)
}
