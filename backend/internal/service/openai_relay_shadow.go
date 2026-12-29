package service

import (
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

const (
	relayWaiverWindow   = time.Minute
	relayShadowCooldown = 2 * time.Minute
	relayShadowMaxKeys  = 8192
)

// Process-local observation only. No scheduling or billing code reads this state.
type relayWaiverShadow struct {
	mu        sync.Mutex
	entries   map[relayShadowKey]relayShadowEntry
	nextSweep time.Time
	announced sync.Once
}

type relayShadowKey struct {
	apiKeyID, accountID int64
	session, model      string
}

type relayShadowEntry struct {
	requestID string
	until     time.Time
	cooling   bool
}

type relayShadowSample struct {
	key        relayShadowKey
	upstreamID string
	started    time.Time
	hit        relayShadowEntry
	waived     bool
}

func (key relayShadowKey) valid() bool {
	return key.accountID > 0 && key.apiKeyID > 0 && key.session != "" && key.model != "" && len(key.model) <= 256
}

// Snapshot the decision before sending, so a concurrent failure cannot turn an
// in-flight request into a hit, and a long response cannot age out its own hit.
func (t *relayWaiverShadow) start(key relayShadowKey, now time.Time) *relayShadowSample {
	sample := &relayShadowSample{key: key, started: now}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !now.Before(t.nextSweep) {
		for k, entry := range t.entries {
			if !now.Before(entry.until) {
				delete(t.entries, k)
			}
		}
		t.nextSweep = now.Add(time.Minute)
	}
	if entry := t.entries[key]; entry.cooling && now.Before(entry.until) {
		sample.hit = entry
	}
	return sample
}

func (t *relayWaiverShadow) finish(sample *relayShadowSample, id string, success bool, now time.Time) (event, relatedID string) {
	key := sample.key
	if !key.valid() {
		if sample.waived {
			return "missing_identity", ""
		}
		return "", ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	entry, exists := t.entries[key]
	if success {
		delete(t.entries, key)
	}
	if sample.hit.cooling {
		return "would_block", sample.hit.requestID
	}
	if !sample.waived {
		if success && now.Before(entry.until) {
			return "reset", entry.requestID
		}
		return "", ""
	}
	if now.Before(entry.until) {
		if entry.cooling || (id != "" && entry.requestID == id) {
			return "ignored", entry.requestID
		}
		t.entries[key] = relayShadowEntry{requestID: id, until: now.Add(relayShadowCooldown), cooling: true}
		return "trigger", entry.requestID
	}
	if !exists && len(t.entries) >= relayShadowMaxKeys {
		return "capacity", ""
	}
	if t.entries == nil {
		t.entries = make(map[relayShadowKey]relayShadowEntry)
	}
	t.entries[key] = relayShadowEntry{requestID: id, until: now.Add(relayWaiverWindow)}
	return "first", ""
}

func (s *OpenAIGatewayService) observeRelayStart(p *openAIPurchase) {
	if s == nil || !p.tokenBilled || !p.account.isOpenAIRelay() {
		return
	}
	s.waiverShadow.announced.Do(func() {
		logger.L().Info("openai.relay_waiver_shadow_active", zap.Duration("window", relayWaiverWindow), zap.Duration("cooldown", relayShadowCooldown))
	})
	key := relayShadowKey{
		apiKeyID: getAPIKeyIDFromContext(p.c), accountID: p.account.ID,
		session: ExtractClientSessionID(p.c), model: strings.TrimSpace(p.requested),
	}
	p.shadow = s.waiverShadow.start(key, time.Now())
}

func (s *OpenAIGatewayService) observeRelayFinish(p *openAIPurchase, result *OpenAIForwardResult, err error) {
	sample := p.shadow
	now := time.Now()
	duration := now.Sub(sample.started)
	success := err == nil && result != nil && !result.ClientDisconnect && result.SucceededForScheduling() &&
		!isOpenAIUpstreamTerminalFailure(p, result) && !p.canReplay()
	upstreamID := firstNonEmpty(sample.upstreamID, p.requestID)
	event, related := s.waiverShadow.finish(sample, upstreamID, success, now)
	if event == "" && duration < 10*time.Minute {
		return
	}
	var gatewayID string
	if p.c != nil && p.c.Request != nil {
		gatewayID, _ = p.c.Request.Context().Value(ctxkey.RequestID).(string)
	}
	terminal := p.meter.terminalEvent
	if terminal == "" && result != nil {
		terminal = result.UpstreamTerminalEvent
	}
	logger.L().Info("openai.relay_waiver_shadow",
		zap.String("shadow_event", event), zap.String("gateway_request_id", gatewayID),
		zap.String("upstream_request_id", upstreamID), zap.String("related_upstream_request_id", related),
		zap.Int64("account_id", sample.key.accountID), zap.Int64("api_key_id", sample.key.apiKeyID),
		zap.String("model", sample.key.model), zap.Bool("session_present", sample.key.session != ""),
		zap.Bool("ws", p.ws), zap.Bool("waived", sample.waived), zap.Bool("success", success),
		zap.String("terminal_event", terminal), zap.Int64("started_ms", sample.started.UnixMilli()),
		zap.Int64("duration_ms", duration.Milliseconds()), zap.Bool("long_request", duration >= 10*time.Minute))
}
