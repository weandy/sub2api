package service

import (
	"net/http"
	"regexp"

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

// isOpenAIDeterministicClientError 判断上游状态码是否表示「请求本身非法」。
//
// 只认 400：同一份请求体换任何账号、重试多少次都会得到同样的结果。
//   - 401/402/403 是网关运营方的凭据/账单问题，继续包成 502，不向客户端暴露上游账号状态。
//   - 404/405 既可能是模型不存在，也可能是上游 base_url 配错，同属运营方问题，保持现状。
//   - 429 已有独立分支映射成 429。
//   - 413 在更上面就按 request-body-too-large 走 failover 了。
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
