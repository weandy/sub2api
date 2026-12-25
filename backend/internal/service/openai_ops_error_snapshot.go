package service

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// OpsErrorSnapshot is built once before protocol conversion. Only the Ops
// event serializer receives it. No response writer reads from this type.
type OpsErrorSnapshot struct {
	Headers   map[string]string `json:"headers,omitempty"`
	Body      json.RawMessage   `json:"body,omitempty"`
	Truncated bool              `json:"truncated,omitempty"`
	Omitted   bool              `json:"omitted,omitempty"`
}

func (s *OpenAIGatewayService) opsSnapshotLimit() int {
	if s == nil || s.cfg == nil || !s.cfg.Gateway.LogUpstreamErrorBody {
		return 0
	}
	limit := s.cfg.Gateway.OpsUpstreamErrorSnapshotMaxBytes
	if limit <= 0 {
		return 8192
	}
	return min(limit, 32<<10)
}

var (
	opsSnapshotID   = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)
	opsSnapshotRate = regexp.MustCompile(`^(?:[0-9]{1,15}(?:\.[0-9]{1,6})?(?:ms|[smhd])?){1,4}$`)
	opsSnapshotEcho = regexp.MustCompile(`(?i)[{}\r\n]|\b(?:AgentAssertion|Basic)\s+|\b(?:invalid|unexpected|unsupported|received|provided|unrecognized|unknown|bad)\b.{0,80}["\x27\x60]|\b(?:invalid value|input value|received input|user provided|expected .+ got)\b|\b(?:prompt|input|output|messages?|instructions|arguments|tool_calls?|encrypted_content|content|request[_ ]?body|cookie|authorization|bearer|api[_ -]?key|password|token|secret)\s*["']?\s*[:=]|(?:提示词|用户输入|对话内容|工具参数)\s*[:：]`)
)

func opsSnapshotText(account *Account, value string) string {
	if account != nil {
		for _, name := range []string{"api_key", "access_token", "refresh_token", "id_token", "session_token", "client_secret", "password", "cookie", "agent_private_key", "agent_runtime_id", "task_id", "session_key"} {
			if secret := strings.TrimSpace(account.GetCredential(name)); secret != "" && strings.Contains(value, secret) {
				return "[redacted]"
			}
		}
	}
	if opsSnapshotEcho.MatchString(value) {
		return "[redacted]"
	}
	return redactModerationCredentials(value)
}

func opsSnapshotHeaders(account *Account, h http.Header) map[string]string {
	var out map[string]string
	for _, name := range []string{"X-Request-Id", "Request-Id", "Retry-After",
		"X-Ratelimit-Limit-Requests", "X-Ratelimit-Limit-Tokens", "X-Ratelimit-Remaining-Requests",
		"X-Ratelimit-Remaining-Tokens", "X-Ratelimit-Reset-Requests", "X-Ratelimit-Reset-Tokens"} {
		value := strings.TrimSpace(h.Get(name))
		if value == "" || len(value) > 128 {
			continue
		}
		switch name {
		case "X-Request-Id", "Request-Id":
			if !opsSnapshotID.MatchString(value) || opsSnapshotText(account, value) != value {
				continue
			}
		case "Retry-After":
			if at, err := http.ParseTime(value); err == nil {
				value = at.UTC().Format(http.TimeFormat)
			} else if !opsSnapshotRate.MatchString(value) {
				continue
			}
		default:
			if !opsSnapshotRate.MatchString(value) {
				continue
			}
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[name] = value
	}
	return out
}

// A relay can return several SSE frames even under an HTTP error status.
// Choose the authoritative terminal before projecting its error fields.
func opsSnapshotDocument(body []byte) []byte {
	if !bodyHasSSEFraming(body) {
		return body
	}
	var failure []byte
	forEachOpenAISSEFrame(string(body), func(event string, data []byte) {
		if event == "response.failed" || (failure == nil && (event == "error" || GatewayResponseIsError(data))) {
			failure = data
		}
	})
	return failure
}

// Project known scalar fields only. An invalid document must never fall back
// to raw text, which can contain request echoes or an HTML error page.
func (s *OpenAIGatewayService) opsErrorSnapshot(c *gin.Context, account *Account, headers map[string]string, body []byte, complete bool) *OpsErrorSnapshot {
	limit := s.opsSnapshotLimit()
	if limit == 0 {
		return nil
	}
	if account != nil && account.IsShadow() {
		if s.accountRepo == nil {
			return &OpsErrorSnapshot{Omitted: true}
		}
		ctx := context.Background()
		if c != nil && c.Request != nil {
			ctx = c.Request.Context()
		}
		resolved, err := resolveCredentialAccount(ctx, s.accountRepo, account)
		if err != nil {
			return &OpsErrorSnapshot{Omitted: true}
		}
		account = resolved
	}
	snap := &OpsErrorSnapshot{Truncated: !complete}
	for key, value := range headers {
		if opsSnapshotText(account, value) != value {
			continue
		}
		if snap.Headers == nil {
			snap.Headers = make(map[string]string)
		}
		snap.Headers[key] = value
	}
	var fields map[string]any
	if complete && len(body) > 0 {
		doc := opsSnapshotDocument(body)
		if gjson.ValidBytes(doc) {
			root := gjson.ParseBytes(doc)
			fields = snap.project(account, root, limit)
			if data := root.Get("data"); data.IsObject() {
				wrapped := make(map[string]any)
				if nested := snap.project(account, data.Get("error"), limit); len(nested) > 0 {
					wrapped["error"] = nested
				}
				if nested := snap.project(account, data.Get("response.error"), limit); len(nested) > 0 {
					wrapped["response"] = map[string]any{"error": nested}
				}
				if len(wrapped) > 0 {
					fields["data"] = wrapped
				}
			}
			if choice := failedChatChoice(doc); choice.Exists() {
				if nested := snap.project(account, choice.Get("error"), limit); len(nested) > 0 {
					fields["choices"] = []any{map[string]any{"error": nested}}
				}
			}
			if nested := snap.project(account, root.Get("error"), limit); len(nested) > 0 {
				fields["error"] = nested
			}
			if nested := snap.project(account, root.Get("response.error"), limit); len(nested) > 0 {
				fields["response"] = map[string]any{"error": nested}
			}
		}
	}
	if len(fields) > 0 {
		snap.Body, _ = json.Marshal(fields)
	} else {
		snap.Omitted = true
	}
	if raw, _ := json.Marshal(snap); len(raw) > limit {
		snap.Body, snap.Omitted, snap.Truncated = nil, true, true
		if raw, _ := json.Marshal(snap); len(raw) > limit {
			snap.Headers = nil
		}
	}
	return snap
}

func (snap *OpsErrorSnapshot) project(account *Account, obj gjson.Result, limit int) map[string]any {
	out := make(map[string]any)
	if !obj.IsObject() {
		return out
	}
	for _, name := range []string{"type", "code", "param", "status", "status_code", "retry_after", "message"} {
		v := obj.Get(name)
		switch v.Type {
		case gjson.Number:
			if len(v.Raw) <= 20 && opsSnapshotText(account, v.Raw) == v.Raw {
				out[name] = json.Number(v.Raw)
			}
		case gjson.String:
			if len(v.Str) > 64<<10 {
				snap.Truncated = true
				continue
			}
			value := opsSnapshotText(account, v.Str)
			maxBytes := min(256, limit/4)
			if name == "message" {
				maxBytes = limit / 2
			}
			if len(value) > maxBytes {
				snap.Truncated = true
				value = strings.ToValidUTF8(value[:maxBytes], "")
			}
			out[name] = value
		}
	}
	return out
}

func (s *OpenAIGatewayService) captureOpsFrame(c *gin.Context, account *Account, payload []byte, requestID string, eventType string) {
	a := currentOpsOpenAIAttempt(c)
	if a == nil || account == nil || a.accountID != account.ID || len(payload) == 0 || s.opsSnapshotLimit() == 0 {
		return
	}
	// Only an authoritative failed terminal may supersede a bare error.
	terminal := eventType == "response.failed" || gjson.GetBytes(payload, "type").Str == "response.failed" || gjson.GetBytes(payload, "response.status").Str == "failed"
	if a.snapshot != nil && (!a.provisionalSnapshot || !terminal) {
		return
	}
	a.provisionalSnapshot = !terminal
	a.snapshotStatus = openAIStreamUpstreamErrorStatus(payload)
	if len(a.responseHeaders) == 0 && requestID != "" {
		a.responseHeaders = opsSnapshotHeaders(account, http.Header{"X-Request-Id": {requestID}})
	}
	a.snapshot = s.opsErrorSnapshot(c, account, a.responseHeaders, payload, true)
}

// AttachPolicyOpsSnapshot supplies the dedicated policy logger with the same
// filtered attempts as the regular Ops logger. The caller queues synchronously.
func (s *OpenAIGatewayService) AttachPolicyOpsSnapshot(c *gin.Context, account *Account, mark *CyberPolicyMark, entry *OpsInsertErrorLogInput) {
	if s.opsSnapshotLimit() == 0 || c == nil || account == nil || mark == nil || entry == nil {
		return
	}
	a := currentOpsOpenAIAttempt(c)
	if a != nil && a.accountID == account.ID {
		if a.snapshot == nil {
			a.snapshot = s.opsErrorSnapshot(c, account, a.responseHeaders, []byte(mark.Body), true)
			a.snapshotStatus = mark.UpstreamStatus
		}
		a.ensureSnapshotEvent(c)
		events, _ := c.Value(OpsUpstreamErrorsKey).([]*OpsUpstreamErrorEvent)
		for _, ev := range events {
			if ev != nil && (ev.Snapshot != nil || ev.Attempt != nil && ev.Attempt.snapshot != nil) {
				entry.UpstreamErrors = append(entry.UpstreamErrors, ev)
			}
		}
		return
	}
	entry.UpstreamErrors = []*OpsUpstreamErrorEvent{{
		Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
		UpstreamStatusCode: mark.UpstreamStatus, Message: openAIPolicyMessage, Kind: "policy",
		Snapshot: s.opsErrorSnapshot(c, account, nil, []byte(mark.Body), true),
	}}
}

// A terminal can be delivered directly by the stream adapter, without the
// regular failover handler creating an Ops event.
func (a *OpsOpenAIAttempt) ensureSnapshotEvent(c *gin.Context) {
	if a == nil || a.snapshot == nil || a != currentOpsOpenAIAttempt(c) {
		return
	}
	events, _ := c.Value(OpsUpstreamErrorsKey).([]*OpsUpstreamErrorEvent)
	for _, ev := range events {
		if ev != nil && ev.Attempt == a {
			return
		}
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		AccountID: a.accountID, Platform: PlatformOpenAI, Kind: "upstream_error",
		Message: a.safeRelayMessage(), UpstreamStatusCode: a.snapshotStatus,
	})
}
