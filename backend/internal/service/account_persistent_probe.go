package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"go.uber.org/zap"
)

var (
	persistentProbeInFlight       sync.Map
	errPersistentProbeUnavailable = infraerrors.ServiceUnavailable("PERSISTENT_PROBE_UNAVAILABLE", "Persistent probe is unavailable.")
	errPersistentProbeModel       = infraerrors.BadRequest("PERSISTENT_PROBE_MODEL_UNSUPPORTED", "The account does not support this probe model.")
)

type PersistentProbeResult struct {
	Model      string `json:"model"`
	Verdict    string `json:"verdict"`
	Reason     string `json:"reason"`
	HTTPStatus int    `json:"http_status"`
}

func (s *AccountTestService) ProbeOpenAIPersistent(ctx context.Context, accountID int64, modelID string) (*PersistentProbeResult, error) {
	if accountID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_ACCOUNT_ID", "Invalid account ID.")
	}
	if !validPersistentProbeModelID(modelID) {
		return nil, infraerrors.BadRequest("INVALID_PROBE_MODEL", "Enter a valid model ID.")
	}
	modelID = strings.TrimSpace(modelID)
	if _, busy := persistentProbeInFlight.LoadOrStore(accountID, struct{}{}); busy {
		return nil, infraerrors.Conflict("PERSISTENT_PROBE_BUSY", "A probe is already running for this account.")
	}
	defer persistentProbeInFlight.Delete(accountID)
	if s == nil || s.accountRepo == nil || s.httpUpstream == nil {
		return nil, errPersistentProbeUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	account, err := s.accountRepo.GetByID(ctx, accountID)
	if errors.Is(err, ErrAccountNotFound) {
		return nil, ErrAccountNotFound
	}
	if err != nil || account == nil || account.ID != accountID {
		return nil, errPersistentProbeUnavailable
	}
	if !account.IsOpenAIOAuth() || account.IsShadow() || account.IsSyntheticUITest() ||
		account.IsOpenAIAgentIdentity() || account.IsOpenAIPersonalAccessToken() ||
		persistentProbeAgentMode(account.GetCredential(openAIAuthModeCredentialKey)) ||
		persistentProbeAgentMode(account.GetCredential(openAIAuthModeLegacyCredentialKey)) {
		return nil, infraerrors.BadRequest("PERSISTENT_PROBE_ACCOUNT_UNSUPPORTED", "This account does not support the persistent probe.")
	}
	if !account.IsModelSupported(modelID) {
		return nil, errPersistentProbeModel
	}
	if !account.IsOpenAIPassthroughEnabled() {
		if mapped, matched := account.ResolveMappedModel(modelID); matched && !validPersistentProbeModelID(mapped) {
			return nil, errPersistentProbeModel
		}
	}
	actual := strings.TrimSpace(ResolveOpenAIAccountUpstreamModelForRequest(account, modelID, false))
	if !validPersistentProbeModelID(actual) || isOpenAIImageGenerationModel(lastOpenAIModelSegment(actual)) ||
		!isOpenAIOAuthServableModel(actual) || persistentProbeSensitiveModel(account, modelID, actual) {
		return nil, errPersistentProbeModel
	}

	result := &PersistentProbeResult{Model: actual, Verdict: persistentInconclusive}
	token := strings.TrimSpace(account.GetOpenAIAccessToken())
	if token == "" {
		result.Reason = "token_missing"
		return result, nil
	}
	proxyURL, ok := persistentProbeProxy(account)
	if !ok {
		result.Reason = "proxy_unavailable"
		return result, nil
	}
	if ctx.Err() != nil {
		result.Reason = persistentProbeTransportReason(ctx, ctx.Err())
		return result, nil
	}
	request := persistentProbeRequest(ctx, account, actual, token)
	resp, err := s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
	if resp != nil {
		result.HTTPStatus = resp.StatusCode
		if resp.Body != nil {
			defer resp.Body.Close()
		}
	}
	if err != nil || resp == nil || resp.Body == nil {
		result.Reason = persistentProbeTransportReason(ctx, err)
		return result, nil
	}
	if (resp.StatusCode == 200 || resp.StatusCode == 400 || resp.StatusCode == 422) &&
		resp.ContentLength > persistentProbeResponseLimit {
		result.Reason = "response_too_large"
		return result, nil
	}
	contentType := resp.Header.Get("Content-Type")
	var diagStage, diagEvent string
	result.Verdict, result.Reason, diagStage, diagEvent = classifyPersistentProbeWithDiag(actual, resp.StatusCode, contentType, resp.Body)
	if ctx.Err() != nil {
		result.Verdict, result.Reason = persistentInconclusive, persistentProbeTransportReason(ctx, ctx.Err())
		diagStage, diagEvent = "context_cancelled", ""
	}
	if result.Verdict == persistentInconclusive &&
		(result.Reason == "invalid_response" || result.Reason == "stream_incomplete" || result.Reason == "stream_error") {
		logger.L().Info("account.persistent_probe.inconclusive",
			zap.Int64("account_id", account.ID),
			zap.String("model", actual),
			zap.Int("http_status", result.HTTPStatus),
			zap.String("reason", result.Reason),
			zap.String("content_type", sanitizePersistentProbeLogToken(contentType, 64)),
			zap.String("diag_stage", diagStage),
			zap.String("diag_event", sanitizePersistentProbeLogToken(diagEvent, 64)),
		)
	}
	return result, nil
}

func persistentProbeRequest(ctx context.Context, account *Account, model, token string) *http.Request {
	payload, _ := json.Marshal(map[string]any{
		"model":        model,
		"reasoning":    map[string]string{"effort": "disabled"},
		"instructions": "Reply with OK.",
		"input": []any{map[string]any{
			"role":    "user",
			"content": []map[string]string{{"type": "input_text", "text": "OK?"}},
		}},
		"stream": true,
		"store":  false,
	})
	ctx = WithHTTPUpstreamRedirectsDisabled(WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileOpenAI))
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, chatgptCodexAPIURL, bytes.NewReader(payload))
	req.GetBody = nil
	req.Host = "chatgpt.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	if ua := account.GetOpenAIUserAgent(); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	applyOpenAICodexProbeHeaders(req.Header)
	enforceCodexIdentityHeadersWithUA(req.Header, account.GetOpenAIUserAgent())
	setOpenAIChatGPTAccountHeaders(req.Header, account)
	return req
}

func validPersistentProbeModelID(raw string) bool {
	model := strings.TrimSpace(raw)
	if model == "" || !utf8.ValidString(raw) || utf8.RuneCountInString(model) > 200 ||
		strings.ContainsAny(model, "*?#\\@") || strings.Contains(model, "://") || strings.HasPrefix(model, "/") ||
		strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return false
	}
	lower := strings.ToLower(model)
	for _, prefix := range []string{"bearer ", "authorization:", "sk-", "sess-", "eyj"} {
		if strings.HasPrefix(lower, prefix) {
			return false
		}
	}
	return true
}

func persistentProbeSensitiveModel(account *Account, requested, actual string) bool {
	for _, field := range []string{"access_token", "refresh_token", "id_token", "api_key", "client_secret", "agent_private_key", "session_token"} {
		if value := strings.TrimSpace(account.GetCredential(field)); value != "" && (value == requested || value == actual) {
			return true
		}
	}
	return false
}

func persistentProbeAgentMode(mode string) bool {
	normalized := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '_' || r == '-' {
			return -1
		}
		return unicode.ToLower(r)
	}, mode)
	return normalized == "agentidentity"
}

func persistentProbeProxy(account *Account) (string, bool) {
	if account.ProxyID == nil {
		return "", true
	}
	p := account.Proxy
	if *account.ProxyID <= 0 || p == nil || p.ID != *account.ProxyID || !p.IsActive() || p.IsExpired(time.Now()) ||
		p.Port < 1 || p.Port > 65535 || p.Host == "" || strings.ContainsAny(p.Host, "/\\?#@[]%") ||
		strings.IndexFunc(p.Host, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) != -1 {
		return "", false
	}
	if strings.Contains(p.Host, ":") {
		if address, err := netip.ParseAddr(p.Host); err != nil || !address.Is6() {
			return "", false
		}
	}
	url, parsed, err := proxyurl.Parse(p.URL())
	if err != nil || parsed == nil || parsed.Hostname() != p.Host || parsed.Port() != strconv.Itoa(p.Port) {
		return "", false
	}
	return url, true
}

func persistentProbeTransportReason(ctx context.Context, err error) string {
	var networkErr net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &networkErr) && networkErr.Timeout()) {
		return "timeout"
	}
	return "transport_error"
}

func sanitizePersistentProbeLogToken(raw string, maxLen int) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(raw))
	if len(cleaned) > maxLen {
		return cleaned[:maxLen]
	}
	return cleaned
}
