package service

import (
	"encoding/json"
	"strings"
	"time"
)

// User-facing errors are rebuilt on read, including rows collected before
// upstream snapshots were introduced. Ops text and target platform are private.
type UserErrorRequest struct {
	ID              int64     `json:"id"`
	CreatedAt       time.Time `json:"created_at"`
	Model           string    `json:"model"`
	InboundEndpoint string    `json:"inbound_endpoint"`
	StatusCode      int       `json:"status_code"`
	Category        string    `json:"category"`
	Platform        string    `json:"platform"`
	Message         string    `json:"message"`
	KeyName         string    `json:"key_name"`
	KeyDeleted      bool      `json:"key_deleted"`
	ClientIP        string    `json:"client_ip,omitempty"`
	GroupName       string    `json:"group_name,omitempty"`
	RequestType     *int16    `json:"request_type,omitempty"`
	Stream          bool      `json:"stream"`
	UserAgent       string    `json:"user_agent,omitempty"`
}

// UserErrorRequestList 是用户错误请求分页结果。
type UserErrorRequestList struct {
	Items    []*UserErrorRequest `json:"items"`
	Total    int                 `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"page_size"`
}

// MapUserErrorCategory 把后端 error_phase + error_type 映射为用户侧粗分类码。
// 返回的是稳定的分类 code（前端做 i18n），不是展示文案。
func MapUserErrorCategory(phase, errType string) string {
	switch phase {
	case "auth":
		return "auth"
	case "routing":
		return "service_unavailable"
	case "account_auth", "upstream", "network":
		return "upstream"
	case "internal":
		return "internal"
	case "request":
		switch errType {
		case "rate_limit_error":
			return "rate_limit"
		case "billing_error", "subscription_error":
			return "quota"
		case "invalid_request_error":
			return "invalid_request"
		case "cyber_policy", ContentModerationActionClaudeSafeguard:
			return "cyber"
		}
	}
	return "other"
}

// CategoryToFilter 把用户侧分类码反向映射为后端过滤条件（plain ANY）。
// 未知分类返回两个空切片（即不施加分类过滤）。
// 注意："other" 与未知分类都走 default 返回空切片——"other" 无对应的 phase/type 组合，无法精确反查，因此等价于不过滤。
func CategoryToFilter(category string) (phases []string, errorTypes []string) {
	switch category {
	case "auth":
		return []string{"auth"}, nil
	case "service_unavailable":
		return []string{"routing"}, nil
	case "upstream":
		return []string{"account_auth", "upstream", "network"}, nil
	case "internal":
		return []string{"internal"}, nil
	case "rate_limit":
		return nil, []string{"rate_limit_error"}
	case "quota":
		return nil, []string{"billing_error", "subscription_error"}
	case "invalid_request":
		return nil, []string{"invalid_request_error"}
	case "cyber":
		return []string{"request"}, []string{"cyber_policy", ContentModerationActionClaudeSafeguard}
	default:
		return nil, nil
	}
}

func userErrorMessage(category string) string {
	switch category {
	case "auth":
		return "Authentication failed."
	case "invalid_request":
		return openAIUpstreamClientErrorFallbackMessage
	case "rate_limit":
		return openAIRateLimitError.Message
	case "quota":
		return "Usage limit reached."
	case "cyber":
		return openAIPolicyMessage
	default:
		return openAIServiceErrorMessage
	}
}

func userErrorProtocol(endpoint string) string {
	switch {
	case strings.Contains(endpoint, "/messages"):
		return PlatformAnthropic
	case strings.Contains(endpoint, "/v1beta/"):
		return PlatformGemini
	case strings.Contains(endpoint, "/responses"), strings.HasPrefix(endpoint, "/v1/"):
		return PlatformOpenAI
	}
	return ""
}

func ToUserErrorRequest(e *OpsErrorLog) *UserErrorRequest {
	if e == nil {
		return nil
	}
	category := MapUserErrorCategory(e.Phase, e.Type)
	clientIP := ""
	if e.ClientIP != nil {
		clientIP = *e.ClientIP
	}
	return &UserErrorRequest{
		ID:              e.ID,
		CreatedAt:       e.CreatedAt,
		Model:           e.RequestedModel,
		InboundEndpoint: e.InboundEndpoint,
		StatusCode:      e.StatusCode,
		Category:        category,
		Platform:        userErrorProtocol(e.InboundEndpoint),
		Message:         userErrorMessage(category),
		KeyName:         e.APIKeyName,
		KeyDeleted:      e.APIKeyDeleted,
		ClientIP:        clientIP,
		GroupName:       e.GroupName,
		RequestType:     e.RequestType,
		Stream:          e.Stream,
		UserAgent:       e.UserAgent,
	}
}

// Only a reconstructed public error envelope is available outside Ops.
type UserErrorRequestDetail struct {
	UserErrorRequest
	ErrorBody string `json:"error_body"`
}

func (e *OpsErrorLogDetail) clientStatus() int {
	if e.DownstreamStatusCode != nil {
		return *e.DownstreamStatusCode
	}
	return e.StatusCode
}

func ToUserErrorRequestDetail(e *OpsErrorLogDetail) *UserErrorRequestDetail {
	if e == nil {
		return nil
	}
	base := ToUserErrorRequest(&e.OpsErrorLog)
	base.StatusCode = e.clientStatus()
	public := publicOpenAIError([]byte(e.ErrorBody), base.StatusCode)
	if public.Code == "" || public.Code == "server_error" {
		public.Message = base.Message
	} else {
		base.Message = public.Message
	}
	body, _ := json.Marshal(map[string]openAIPublicError{"error": public})
	return &UserErrorRequestDetail{UserErrorRequest: *base, ErrorBody: string(body)}
}
