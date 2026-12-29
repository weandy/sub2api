package service

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// Delivery to the provider and delivery to the client are independent. Only
// positive evidence that the provider did not accept a turn permits replay.
type openAICommitment string

const (
	openAINotSent  openAICommitment = "not_sent"
	openAIRejected openAICommitment = "rejected"
	openAIAccepted openAICommitment = "accepted"
	openAIUnknown  openAICommitment = "unknown"
)

type openAIPurchaseKey struct{}

type openAIPurchase struct {
	attempt                    *OpsOpenAIAttempt
	capture                    *relayCaptureAttempt
	toolTransform              string
	state                      openAICommitment
	status                     int
	c                          *gin.Context
	account                    *Account
	requested, sent, requestID string
	tokenBilled, ws, stream    bool
	serviceTier                *string
	inputTokens                int
	meter                      openAIOutputMeter
	shadow                     *relayShadowSample
}

func beginOpenAIPurchase(ctx context.Context, c *gin.Context, account *Account, body []byte, tokenBilled bool) (context.Context, *openAIPurchase) {
	if account == nil || !account.IsOpenAI() {
		return ctx, nil
	}
	p := &openAIPurchase{state: openAINotSent, c: c, account: account, tokenBilled: tokenBilled}
	if tokenBilled {
		p.requested = gjson.GetBytes(body, "model").String()
		p.serviceTier = extractOpenAIServiceTierFromBody(body)
		p.stream = gjson.GetBytes(body, "stream").Bool()
	}
	if c != nil {
		c.Set(openAICompactionInputContextKey, tokenBilled && OpenAIInputCarriesCompaction(body))
	}
	return context.WithValue(ctx, openAIPurchaseKey{}, p), p
}

func openAIPurchaseFromContext(ctx context.Context) *openAIPurchase {
	p, _ := ctx.Value(openAIPurchaseKey{}).(*openAIPurchase)
	return p
}

func (p *openAIPurchase) ran() bool {
	if p.meter.ran() {
		return true
	}
	observer := upstreamResponseModelObserverFromContext(p.c)
	return !p.ws && observer != nil && observer.meter.ran()
}

func (p *openAIPurchase) canReplay() bool {
	return p == nil || p.state == openAINotSent || p.state == openAIRejected
}

var errOpenAIPricingMissing = errors.New("Model pricing is unavailable")
var errOpenAIPurchaseInterrupted = errors.New("Request could not be completed")

func (s *OpenAIGatewayService) preflightOpenAIPrice(ctx context.Context, account *Account, models ...string) error {
	if account == nil || !account.IsOpenAI() || (s.resolver == nil && s.billingService == nil) {
		return nil
	}
	group := ollamaCloudBillingGroupFromContext(ctx)
	var groupID *int64
	if group != nil {
		groupID = &group.ID
	}
	for _, model := range usageBillingModelCandidates("", models...) {
		if s.resolver != nil {
			resolved := s.resolver.Resolve(ctx, PricingInput{Model: model, Group: group, GroupID: groupID})
			if resolved != nil && (resolved.Mode != BillingModeToken || s.resolver.GetIntervalPricing(resolved, 1) != nil) {
				return nil
			}
		} else if price, err := s.billingService.GetModelPricing(model); err == nil && price != nil {
			return nil
		}
	}
	return errOpenAIPricingMissing
}

func (s *OpenAIGatewayService) startOpenAIHTTPPurchase(req *http.Request, p *openAIPurchase) error {
	if !p.canReplay() {
		return errOpenAIPurchaseInterrupted
	}
	if p.c != nil {
		p.sent = p.c.GetString(OpsUpstreamModelKey)
	}
	if p.tokenBilled {
		if err := s.preflightOpenAIPrice(req.Context(), p.account, p.sent, p.requested); err != nil {
			if p.c == nil || !p.c.GetBool("openai_ws_http_bridge") {
				writeServiceLocalInvalidRequestResponse(p.c, err.Error())
			}
			return err
		}
	}
	if p.attempt != nil && p.attempt.snapshot != nil {
		p.attempt.Execution = string(p.state)
	}
	p.attempt = beginOpsOpenAIAttempt(p.c, p.account, p.sent)
	if p.attempt != nil {
		p.attempt.ToolTransform = p.toolTransform
	}
	p.status = 0
	p.requestID = ""
	p.state = openAIUnknown
	s.observeRelayStart(p)
	return nil
}

func (s *OpenAIGatewayService) observeOpenAIHTTPPurchase(p *openAIPurchase, resp *http.Response, err error) {
	if resp == nil {
		var op *net.OpError
		var dns *net.DNSError
		if !openAIUpstreamRequestMayHaveReachedUpstreamViaPlugin(err) &&
			(errors.As(err, &dns) || isOpenAIDialRefusal(err) || (errors.As(err, &op) && isConnectionSetupOp(op.Op)) || errors.Is(err, errOpenCodeGoProxyInvalid)) {
			p.state = openAINotSent
		}
		return
	}
	p.status = resp.StatusCode
	p.requestID = resp.Header.Get("X-Request-Id")
	if p.shadow != nil {
		p.shadow.upstreamID = UpstreamRequestIDFromHeaders(p.account, resp.Header)
	}
	if p.attempt != nil && s.opsSnapshotLimit() > 0 {
		p.attempt.responseHeaders = opsSnapshotHeaders(p.account, resp.Header)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		p.state = openAIAccepted
		return
	}
	if resp.StatusCode < 400 || resp.Body == nil {
		return
	}
	body, _, complete := s.readOpenAIUpstreamErrorWithCompleteness(resp)
	if p.attempt != nil {
		p.attempt.classifyRelay(p.account, resp.StatusCode, resp.Header, body)
		p.attempt.snapshotStatus = resp.StatusCode
		p.attempt.snapshot = s.opsErrorSnapshot(p.c, p.account, p.attempt.responseHeaders, body, complete)
	}
	if bodyHasSSEFraming(body) {
		p.state = openAIAccepted
		uncertain := err != nil
		forEachOpenAISSEFrame(string(body), func(event string, data []byte) {
			p.meter.observe(data, event)
			if p.account != nil && p.account.isOpenAIRelay() && (p.status == 400 || p.status == 503) && string(data) != "[DONE]" {
				uncertain = uncertain || uncertainRelayOutcome(data) || isolatedStreamStatus(p.account, data) != 0
			}
		})
		// Some relays put the refusing stream behind an error status.
		if complete && !uncertain && !p.meter.ran() && resp.StatusCode != http.StatusGatewayTimeout && resp.StatusCode != 524 &&
			openAIRejectionReason(p.account, resp.StatusCode, body) != "" {
			p.state = openAIRejected
		}
		return
	}
	if len(body) > 0 {
		p.meter.observe(body, "")
	}
	if p.meter.ran() || openAIHasAcceptanceEvidence(body) {
		p.state = openAIAccepted
		return
	}
	// Rewinding an error body can make a truncated reply look complete.
	// Preserve this first read's verdict before the status-only fallback.
	if p.account != nil && p.account.isOpenAIRelay() && (p.status == 400 || p.status == 503) && uncertainRelayOutcome(body) {
		return
	}
	if err != nil || !complete {
		return
	}
	switch resp.StatusCode {
	case http.StatusGatewayTimeout, 524:
	case 400, 401, 402, 403, 404, 405, 407, 413, 415, 422, 429, http.StatusServiceUnavailable:
		p.state = openAIRejected
	default:
		if openAIRejectionReason(p.account, resp.StatusCode, body) != "" {
			p.state = openAIRejected
		}
	}
}

func openAIHasAcceptanceEvidence(body []byte) bool {
	root := gjson.ParseBytes(body)
	for _, path := range openAIResponseEnvelopes {
		obj := root
		if path != "" {
			obj = root.Get(path)
			if !obj.IsObject() {
				continue
			}
		}
		for _, field := range []string{"output", "choices", "tool_calls"} {
			if obj.Get(field+".#").Int() > 0 {
				return true
			}
		}
		id := obj.Get("id").String()
		if (strings.HasPrefix(id, "resp_") || obj.Get("response.id").Exists()) || obj.Get("usage").Exists() || obj.Get("incomplete_details").Exists() ||
			obj.Get("status").String() == "in_progress" || strings.HasPrefix(obj.Get("type").String(), "response.") {
			return true
		}
	}
	return false
}

// Count each representation separately. A terminal snapshot can repeat all
// previous deltas, so only the largest estimate is charged.
type openAIOutputMeter struct {
	deltas, items, snapshot openAITextCount
	usage                   OpenAIUsage
	terminalEvent           string
	outputEvent             bool
}

// ran reports whether the upstream did any work on this turn.
func (m *openAIOutputMeter) ran() bool {
	return m.outputEvent || m.visibleBytes() > 0 || openAIUsageHasTokens(&m.usage)
}

// observeOutputEvent marks events that exist only once a turn is running,
// including output items that carry no countable text.
func (m *openAIOutputMeter) observeOutputEvent(data []byte, event string) {
	switch {
	case event == "" || event == "error" || openAIStreamEventIsMetadata(event):
	case event == "response.failed":
		m.outputEvent = m.outputEvent || len(gjson.GetBytes(data, "response.output").Array()) > 0
	case strings.HasPrefix(event, "response.") || strings.HasPrefix(event, "content_block"):
		m.outputEvent = true
	}
}

func (m *openAIOutputMeter) visibleBytes() int {
	return max(max(m.deltas.size(), m.items.size()), m.snapshot.size())
}

func (m *openAIOutputMeter) visibleTokens() int {
	return max(max(m.deltas.tokens(), m.items.tokens()), m.snapshot.tokens())
}

func (m *openAIOutputMeter) observeSnapshot(n openAITextCount) {
	if n.tokens() > m.snapshot.tokens() || (n.tokens() == m.snapshot.tokens() && n.size() > m.snapshot.size()) {
		m.snapshot = n
	}
}

func (m *openAIOutputMeter) observe(data []byte, event string) {
	if event == "" {
		event = gjson.GetBytes(data, "type").String()
	}
	trimmedEvent := strings.TrimSpace(event)
	if trimmedEvent == "error" || isUpstreamResponseModelTerminalEvent(trimmedEvent) {
		m.terminalEvent = trimmedEvent
	}
	m.observeOutputEvent(data, trimmedEvent)
	if bytes.Contains(data, []byte(`"usage"`)) {
		if usage, ok := extractOpenAIUsageFromJSONBytes(data); ok && openAIUsageHasTokens(&usage) {
			if isUpstreamResponseModelTerminalEvent(event) {
				m.usage = usage
			} else {
				mergeOpenAIUsageNonZero(&m.usage, usage)
			}
		}
	}
	switch event {
	case "response.output_text.delta", "response.reasoning_text.delta", "response.reasoning_summary_text.delta", "response.function_call_arguments.delta", "response.refusal.delta":
		m.deltas.add(gjson.GetBytes(data, "delta").String())
		return
	case "response.output_item.done":
		m.items.addItem(gjson.GetBytes(data, "item"))
		return
	case "response.output_text.done", "response.reasoning_text.done", "response.reasoning_summary_text.done":
		var n openAITextCount
		n.add(gjson.GetBytes(data, "text").String())
		m.observeSnapshot(n)
		return
	case "content_block_delta":
		m.deltas.addFields(gjson.GetBytes(data, "delta"))
		return
	}
	if event != "" && !isUpstreamResponseModelTerminalEvent(event) && !strings.HasPrefix(event, "chat.completion") {
		return
	}
	root := gjson.ParseBytes(data)
	if data := root.Get("data"); data.IsObject() {
		root = data
	}
	if response := root.Get("response"); response.Exists() {
		root = response
	}
	var n openAITextCount
	for _, choice := range root.Get("choices").Array() {
		if choice.Get("delta.tool_calls").Exists() || choice.Get("message").Exists() {
			m.outputEvent = true
		}
		m.deltas.addFields(choice.Get("delta"))
		n.addFields(choice.Get("message"))
		n.add(choice.Get("text").String())
	}
	for _, item := range root.Get("output").Array() {
		n.addItem(item)
	}
	n.addFields(root)
	m.observeSnapshot(n)
}

func (n *openAITextCount) addItem(item gjson.Result) {
	n.addFields(item)
	for _, part := range item.Get("summary").Array() {
		n.addFields(part)
	}
}

func (n *openAITextCount) addFields(item gjson.Result) {
	if !item.IsObject() {
		return
	}
	for _, key := range []string{"text", "output_text", "reasoning", "reasoning_content", "thinking", "arguments", "refusal"} {
		if v := item.Get(key); v.Type == gjson.String {
			n.add(v.String())
		}
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		n.add(content.String())
	} else if content.IsArray() {
		for _, part := range content.Array() {
			n.add(part.Get("text").String())
			n.add(part.Get("thinking").String())
		}
	}
	for _, call := range item.Get("tool_calls").Array() {
		n.add(call.Get("function.arguments").String())
	}
}

func (r *OpenAIForwardResult) HasBillableUsage() bool {
	return r != nil && (openAIUsageHasTokens(&r.Usage) || r.ImageCount > 0 || r.VideoCount > 0 ||
		r.SearchCount > 0 || r.WebSearchCalls > 0 || r.AudioUsage != nil)
}

func (s *OpenAIGatewayService) finishOpenAIPurchase(ctx context.Context, p *openAIPurchase, result *OpenAIForwardResult, err error) (final *OpenAIForwardResult, finalErr error) {
	if p != nil && p.shadow != nil {
		defer func() { s.observeRelayFinish(p, final, finalErr) }()
	}
	if p != nil && p.attempt != nil {
		var failure *UpstreamFailoverError
		if errors.As(err, &failure) {
			failure.attempt = p.attempt
		}
		defer func() {
			p.finishOpsAttempt(failure, final, finalErr)
			if a := p.capture; a != nil {
				a.DownstreamCommitted = p.c.Writer.Written()
				a.Execution = p.state
				a.SemanticOutput = p.ran()
				if failure != nil {
					a.StreamErrorCode = failure.StreamReadErrorCode
				}
				if finalErr != nil {
					a.Failure = finalErr.Error()
				}
				if final != nil {
					a.Usage = final.Usage
					a.TerminalEvent = final.UpstreamTerminalEvent
					a.FirstTokenMS = final.FirstTokenMs
					a.ClientDisconnect = final.ClientDisconnect
				}
			}
		}()
	}
	if p.canReplay() {
		return result, err
	}
	// A stream can still open with a refusal. It is then no different from the
	// same error returned as an HTTP status.
	var rejected *UpstreamFailoverError
	// A non-relay stream may recover from a read failure before the
	// first semantic event. An accepted relay purchase must never be repeated.
	if !p.ws && p.stream && p.account != nil && !p.account.isOpenAIRelay() &&
		p.status == http.StatusOK && errors.As(err, &rejected) && rejected.StreamReadErrorCode != "" &&
		!p.ran() && !sawProvisionalRelayError(p.c) && ctx.Err() == nil &&
		(result == nil || (!result.ClientDisconnect && !result.HasBillableUsage())) {
		p.state = openAIRejected
		return nil, err
	}
	if !sawProvisionalRelayError(p.c) && (p.ws || p.status >= 200 && p.status < 300) && errors.As(err, &rejected) && isOpenAIRejectionReason(rejected.Reason) && !p.ran() {
		p.state = openAIRejected
		return nil, err
	}
	if signal, ok := asOpenAICompactFallbackSignal(err); ok {
		s.recordOpenAIStreamUpstreamError(p.c, p.account, p.c != nil && p.c.GetBool("openai_passthrough"), p.requestID, "http_error", signal.payload, signal.message)
		err = errOpenAIPurchaseInterrupted
	}
	// A failover error can otherwise escape through several protocol adapters,
	// including the WS current-turn retry wrapper, even before the first write.
	var failover *UpstreamFailoverError
	if errors.As(err, &failover) {
		failover.NextAccountAction = NextAccountStop
		failover.RetryableOnSameAccount = false
		failover.SafeToFailoverAfterWrite = false
		if failover.IsOpenAIContextExceeded() {
			// The client must still learn that the prompt is too long.
			return nil, err
		}
		if (failover.ConnectionResetBeforeOutput && failover.StreamReadErrorCode == "") || failover.StatusCode == 524 || failover.StatusCode == http.StatusGatewayTimeout ||
			(p.state == openAIUnknown && p.status == 0) {
			err = errOpenAIPurchaseInterrupted
		}
	}
	observer := upstreamResponseModelObserverFromContext(p.c)
	if observer != nil && p.tokenBilled && !p.ws && !openAIUsageHasTokens(&p.meter.usage) && p.meter.visibleBytes() == 0 {
		p.meter = observer.meter
	}
	if failover != nil && bytes.Contains(failover.ResponseBody, []byte(grokMissingUsageErrorCode)) {
		logger.L().Error("openai.purchase_pending_reconciliation", zap.Int64("account_id", p.account.ID), zap.String("request_id", p.requestID), zap.String("reason", grokMissingUsageErrorCode))
		return nil, err
	}
	if result == nil && (openAIUsageHasTokens(&p.meter.usage) || p.meter.visibleBytes() > 0) {
		result = &OpenAIForwardResult{Model: p.requested, UpstreamModel: p.sent, RequestID: p.requestID, OpenAIWSMode: p.ws, Stream: p.stream, ServiceTier: p.serviceTier}
		if !p.ws && observer != nil {
			result.UpstreamResponseModel = observer.Model()
			result.UpstreamResponseModelConflict = observer.Conflict()
			result.UpstreamResponseServiceTier = observer.ServiceTier()
		}
	}
	if result != nil {
		if result.RequestID != "" {
			p.requestID = result.RequestID
		}
		if !openAIUsageHasTokens(&result.Usage) {
			result.Usage = p.meter.usage
		}
		if result.HasBillableUsage() {
			if failover != nil {
				err = errOpenAIPurchaseInterrupted
			}
			if openAIUsageHasTokens(&result.Usage) {
				s.trackMissingOpenAIUsage(ctx, p.account, false)
			}
			return result, err
		}
		success := err == nil && result.SucceededForScheduling() && !result.ClientDisconnect
		if p.tokenBilled && !success && p.meter.visibleBytes() > 0 && isOpenAIUpstreamTerminalFailure(p, result) {
			if p.shadow != nil {
				p.shadow.waived = true
			}
			terminalEvent := p.meter.terminalEvent
			if terminalEvent == "" {
				terminalEvent = result.UpstreamTerminalEvent
			}
			logger.L().Info("openai.stream_failed_without_usage_waived",
				zap.Int64("account_id", p.account.ID),
				zap.String("request_id", p.requestID),
				zap.String("terminal_event", terminalEvent),
				zap.Int("visible_output_tokens", p.meter.visibleTokens()),
			)
			if failover != nil || errors.Is(err, errOpenAIPurchaseInterrupted) {
				return nil, err
			}
			return result, err
		}
		if p.tokenBilled && (success || p.meter.visibleBytes() > 0) &&
			!requiresBillableGrokChatUsage(p.account, p.requested, p.sent, result.Model, result.UpstreamModel) {
			result.Usage = OpenAIUsage{InputTokens: max(1, p.inputTokens), OutputTokens: p.meter.visibleTokens()}
			result.UsageEstimated = true
			if failover != nil {
				err = errOpenAIPurchaseInterrupted
			}
			logger.L().Warn("openai.missing_usage", zap.Bool("usage_estimated", true), zap.Int64("account_id", p.account.ID),
				zap.String("request_id", p.requestID), zap.Int("input_tokens", result.Usage.InputTokens), zap.Int("output_tokens", result.Usage.OutputTokens))
			appendOpsUpstreamError(p.c, OpsUpstreamErrorEvent{AccountID: p.account.ID, Platform: p.account.Platform, UpstreamRequestID: p.requestID,
				Kind: "missing_usage", UsageEstimated: true, Message: "Estimated usage from request and visible output"})
			s.trackMissingOpenAIUsage(ctx, p.account, true)
			return result, err
		}
	}
	logger.L().Error("openai.purchase_pending_reconciliation", zap.Int64("account_id", p.account.ID), zap.String("request_id", p.requestID),
		zap.String("model", p.sent), zap.String("commitment", string(p.state)), zap.Error(err))
	if failover != nil || errors.Is(err, errOpenAIPurchaseInterrupted) {
		return nil, err
	}
	return result, err
}

type openAIMissingUsageStreak struct {
	start time.Time
	count int
}

type openAIMissingUsageTracker struct {
	sync.Mutex
	accounts map[int64]openAIMissingUsageStreak
}

func (s *OpenAIGatewayService) trackMissingOpenAIUsage(ctx context.Context, account *Account, missing bool) {
	if account.Type != AccountTypeAPIKey || account.ID <= 0 {
		return
	}
	t := &s.missingUsage
	t.Lock()
	if !missing {
		delete(t.accounts, account.ID)
		t.Unlock()
		return
	}
	if t.accounts == nil {
		t.accounts = make(map[int64]openAIMissingUsageStreak)
	}
	now := time.Now()
	entry := t.accounts[account.ID]
	if now.Sub(entry.start) > 2*time.Minute {
		entry = openAIMissingUsageStreak{start: now}
	}
	entry.count++
	t.accounts[account.ID] = entry
	t.Unlock()
	if entry.count != 3 {
		return
	}
	until := now.Add(2 * time.Minute)
	logger.L().Error("openai.missing_usage_cooldown", zap.Int64("account_id", account.ID), zap.Int("consecutive", entry.count), zap.Time("until", until))
	s.BlockAccountScheduling(account, until, "missing_usage")
	if s.accountRepo != nil {
		stateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAIAccountStateUpdateTimeout)
		defer cancel()
		if err := s.accountRepo.SetTempUnschedulable(stateCtx, account.ID, until, "missing_usage"); err != nil {
			logger.L().Error("openai.missing_usage_cooldown_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		}
	}
}

func validOpenAIUnmeteredResponse(body []byte) bool {
	return gjson.ValidBytes(body) && (gjson.GetBytes(body, "output").IsArray() || gjson.GetBytes(body, "choices").IsArray() || gjson.GetBytes(body, "status").String() == "completed")
}

func (s *OpenAIGatewayService) newOpenAIWSPurchase(c *gin.Context, account *Account, requested, sent string, payload []byte) *openAIPurchase {
	if c != nil {
		c.Set(openAICompactionInputContextKey, OpenAIInputCarriesCompaction(payload))
	}
	p := &openAIPurchase{attempt: beginOpsOpenAIAttempt(c, account, sent), state: openAIUnknown, ws: true, c: c, account: account, requested: requested, sent: sent, tokenBilled: true, inputTokens: estimateOpenAIInputTokensConservative(payload)}
	s.observeRelayStart(p)
	return p
}

func isOpenAIUpstreamTerminalFailure(p *openAIPurchase, result *OpenAIForwardResult) bool {
	if p != nil && (p.meter.terminalEvent == "response.failed" || p.meter.terminalEvent == "error") {
		return true
	}
	return result != nil && (result.UpstreamTerminalEvent == "response.failed" || result.UpstreamTerminalEvent == "error")
}

// isConnectionSetupOp reports the net.OpError operations that fail before a
// connection to the upstream exists, so no request byte can have been sent.
// SOCKS and HTTP proxies wrap the underlying "dial" error in their own Op.
func isConnectionSetupOp(op string) bool {
	return op == "dial" || op == "socks connect" || op == "proxyconnect"
}

// Some transports flatten net.OpError before returning it to the gateway.
func isOpenAIDialRefusal(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.HasPrefix(msg, "dial tcp ") && strings.HasSuffix(msg, ": connect: connection refused")
}
