package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/candy"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyutil"
)

type candyResolver struct {
	accounts  AccountRepository
	groups    GroupRepository
	channels  ChannelRepository
	settings  SettingRepository
	slots     *ConcurrencyService
	gateway   *OpenAIGatewayService
	plugins   *PluginManager
	transport func() *http.Transport
}

func ProvideCandyProbes(db *sql.DB, accounts AccountRepository, groups GroupRepository, channels ChannelRepository, settings SettingRepository, slots *ConcurrencyService, gateway *OpenAIGatewayService, plugins *PluginManager) *candy.Probes {
	probes := candy.NewProbes(db, &candyResolver{accounts, groups, channels, settings, slots, gateway, plugins, candyTransport})
	if gateway != nil {
		gateway.candyShadow = &probes.Shadow
	}
	return probes
}

func (s *candyResolver) Resolve(ctx context.Context, id int64, cfg candy.ProbeSettings, acquire bool) candy.ProbeRoute {
	// Legacy grants may still settle CNY receipts but can no longer dispatch.
	if cfg.Identity != "account" && cfg.Identity != "dedicated" {
		return candy.ProbeRoute{Blocked: "paused"}
	}
	a, err := s.accounts.GetByID(ctx, id)
	if err != nil || a == nil || a.ID != id {
		return candy.ProbeRoute{Blocked: "account"}
	}
	if a.Concurrency <= 1 || s.slots == nil || s.slots.cache == nil {
		return candy.ProbeRoute{Blocked: "capacity"}
	}
	if !acquire {
		route := s.resolve(ctx, a, cfg)
		route.AccountUpdatedAt = a.UpdatedAt
		return route
	}
	waiting, err := s.slots.GetAccountWaitingCount(ctx, id)
	if err != nil || waiting != 0 {
		return candy.ProbeRoute{Blocked: "capacity"}
	}
	slot, err := s.slots.AcquireAccountSlot(ctx, id, a.Concurrency-1)
	if err != nil || slot == nil || !slot.Acquired {
		return candy.ProbeRoute{Blocked: "capacity"}
	}
	current, err := s.accounts.GetByID(ctx, id)
	if err != nil || current == nil || current.ID != id || current.Concurrency != a.Concurrency {
		slot.ReleaseFunc()
		return candy.ProbeRoute{Blocked: "target_changed"}
	}
	route := s.resolve(ctx, current, cfg)
	if route.Blocked == "" {
		// Re-check authoritative rows under the dispatch transaction. No network
		// operation runs while these locks are held.
		check := route.Check
		route.Check = func(ctx context.Context, tx *sql.Tx) bool {
			return !s.plugins.ShouldRouteOpenAIOAuth(current) && check(ctx, tx)
		}
	}
	route.Release = slot.ReleaseFunc
	return route
}

func (s *candyResolver) eligible(ctx context.Context, a *Account, model string, capability OpenAIEndpointCapability) bool {
	raw, err := s.settings.GetValue(ctx, SettingKeyOpsAdvancedSettings)
	if err != nil && !errors.Is(err, ErrSettingNotFound) {
		return false
	}
	ops := defaultOpsAdvancedSettings()
	if strings.TrimSpace(raw) != "" {
		if json.Unmarshal([]byte(raw), ops) != nil {
			return false
		}
		normalizeOpsAdvancedSettings(ops)
	}
	ctx = withOpenAIQuotaAutoPauseSettings(ctx, ops.OpenAIAccountQuotaAutoPause)
	if openAICompatibleAccountEligibilityFailureReasonBeforeProfit(ctx, a, PlatformOpenAI, model, false, capability) != "" {
		return false
	}
	raw, err = s.settings.GetValue(ctx, SettingKeyAccountSchedulingThresholds)
	if err != nil && !errors.Is(err, ErrSettingNotFound) {
		return false
	}
	thresholds, err := parseAccountSchedulingThresholdsSetting(raw)
	return err == nil && !EvaluateAccountSchedulingThreshold(a, thresholds, time.Now()).ShouldPause
}

func (s *candyResolver) resolve(ctx context.Context, a *Account, cfg candy.ProbeSettings) candy.ProbeRoute {
	block := func(reason string) candy.ProbeRoute { return candy.ProbeRoute{Blocked: reason} }
	deadline := time.Now().Add(time.Duration(cfg.Timeout+10) * time.Second)
	if !(a.IsOpenAIOAuth() || a.IsOpenAIApiKey()) || a.IsShadow() || a.IsSyntheticUITest() || a.IsOpenAIPersonalAccessToken() || a.IsOpenAIAgentIdentity() || a.routesByModel() || a.IsAdaptiveAPIProtocol() {
		return block("unsupported")
	}
	if a.IsTLSFingerprintEnabled() || len(a.GetHeaderOverrides()) != 0 || s.plugins.ShouldRouteOpenAIOAuth(a) {
		return block("plugin")
	}
	if cfg.Identity == "dedicated" && !a.IsOpenAIApiKey() {
		return block("unsupported")
	}
	// Proxied OAuth always targets the fixed Codex origin. Never hand a
	// configurable API origin to a remote resolver or fall back to direct.
	var proxyURL *url.URL
	var proxyUpdated time.Time
	if a.ProxyID != nil || a.Proxy != nil {
		proxy := a.Proxy
		if !a.IsOpenAIOAuth() || a.ProxyID == nil || proxy == nil || proxy.ID != *a.ProxyID ||
			!proxy.IsActive() || proxy.IsExpired(deadline) || proxy.UpdatedAt.IsZero() ||
			proxy.Port < 1 || proxy.Port > 65535 {
			return block("plugin")
		}
		_, parsed, err := proxyurl.Parse(proxy.URL())
		if err != nil || parsed == nil {
			return block("plugin")
		}
		proxyURL, proxyUpdated = parsed, proxy.UpdatedAt
	}
	if !a.IsSchedulable() || a.ExpiresAt != nil && !a.ExpiresAt.After(deadline) {
		return block("account")
	}
	g, err := s.groups.GetByIDLite(ctx, cfg.Group)
	if err != nil || g == nil || g.ID != cfg.Group || !slices.Contains(a.GroupIDs, g.ID) || g.Platform != PlatformOpenAI || !g.IsActive() ||
		!g.ModelAllowlist.Allows(cfg.Model) || g.RequireOAuthOnly && !a.IsOpenAIOAuth() || g.RequirePrivacySet && !a.IsPrivacySet() {
		return block("group_denied")
	}
	if g.ForceOpenAIFast || g.ForceOpenAIUltrafast || g.ClaudeCodeOnly {
		return block("unsupported")
	}
	if g.ProfitControlEnabled {
		threshold := clampProfitControlThreshold(g.RateMultiplier * g.PeakMultiplierAt(time.Now()) * (1 - g.ProfitMinMargin - g.ProfitSafetyBuffer))
		if a.RateMultiplier == nil || *a.RateMultiplier < 0 || math.IsNaN(*a.RateMultiplier) || math.IsInf(*a.RateMultiplier, 0) || profitControlOverThreshold(*a.RateMultiplier, threshold) {
			return block("price")
		}
	}
	model, capability, protocol := cfg.Model, OpenAIEndpointCapabilityResponses, APIProtocolResponses
	if cfg.Protocol == "chat" {
		model, capability, protocol = NormalizeOpenAICompatRequestedModel(model), OpenAIEndpointCapabilityChatCompletions, APIProtocolChatCompletions
	}
	channelID, err := s.channels.GetChannelIDByGroupID(ctx, g.ID)
	if err != nil {
		return block("mapping_error")
	}
	var lookup *channelLookup
	mapping := ChannelMappingResult{MappedModel: model}
	if channelID != 0 {
		ch, err := s.channels.GetByID(ctx, channelID)
		if err != nil || ch == nil || ch.ID != channelID || !ch.IsActive() || !slices.Contains(ch.GroupIDs, g.ID) {
			return block("mapping_error")
		}
		cache := populateChannelCache([]Channel{*ch}, map[int64]string{g.ID: g.Platform})
		lookup = &channelLookup{cache: cache, channel: cache.byID[channelID], platform: g.Platform}
		mapping = resolveMapping(lookup, g.ID, model)
	}
	if !s.eligible(ctx, a, mapping.MappedModel, capability) {
		return block("ineligible")
	}
	mapped := ResolveOpenAIAccountUpstreamModelForRequest(a, mapping.MappedModel, false)
	if !candy.ValidModel(mapped) || !a.IsSchedulableForModelWithContext(ctx, mapped) {
		return block("ineligible")
	}
	if lookup != nil {
		restricted := billingModelForRestriction(mapping.BillingModelSource, model, mapping.MappedModel)
		if restricted == "" {
			restricted = mapped
		}
		if checkRestricted(lookup, g.ID, restricted) {
			return block("group_denied")
		}
	}
	if resolveUpstreamProtocol(a, protocol, mapped, nil) != protocol || a.IsOpenAIOAuth() && cfg.Protocol != "responses" {
		return block("unsupported")
	}
	body, err := candyBody(mapped, cfg, a.IsOpenAIOAuth())
	if err != nil {
		return block("unsupported")
	}
	if _, changed, err := ApplyOpenAIReasoningEffortPolicy(body, g.MaxReasoningEffort, g.ReasoningEffortMappings, g.MaxReasoningEffortOverLimit); err != nil || changed {
		return block("effort_denied")
	}
	target, token, identity := chatgptCodexURL, a.GetOpenAIAccessToken(), a.GetChatGPTAccountID()
	var revision string
	var verifiedAt *time.Time
	headers := make(http.Header)
	if ua := a.GetOpenAIUserAgent(); ua != "" {
		headers.Set("User-Agent", ua)
	}
	if s.gateway.cfg != nil && s.gateway.cfg.Gateway.ForceCodexCLI {
		headers.Set("User-Agent", CodexCanonicalUserAgent())
	}
	if a.IsOpenAIOAuth() {
		expiry := a.GetOpenAITokenExpiresAt()
		if expiry == nil || !expiry.After(deadline) || identity == "" || a.GetChatGPTUserID() == "" {
			return block("expired")
		}
		revision = a.GetChatGPTUserID()
		setOAuthTestHeaders(headers, a, s.gateway.codexIdentityOverrideUA(a))
	} else {
		base, err := s.gateway.validateUpstreamBaseURL(a.GetOpenAIBaseURL())
		if err != nil || a.UpdatedAt.IsZero() {
			return block("unsupported")
		}
		// The provider feed attests this exact account snapshot. A freshness
		// update alone never changes the calibrated route or its price version.
		verifiedAt = &a.UpdatedAt
		token = ""
		if cfg.Identity == "account" {
			token = a.GetOpenAIApiKey()
			if token == "" || strings.ContainsAny(token, " \r\n\t") {
				return block("probe_credential")
			}
			// Invalidate calibration on key rotation, without persisting the key.
			revision = fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
		}
		target = buildOpenAIResponsesURLForPlatform(a.Platform, base)
		if cfg.Protocol == "chat" {
			target = buildOpenAIChatCompletionsURL(base)
		}
	}
	if a.IsOpenAIOAuth() && strings.TrimSpace(token) == "" {
		return block("expired")
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || isBlockedHostname(u.Hostname()) {
		return block("unsupported")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && isPrivateIP(ip) {
		return block("unsupported")
	}
	header := UpstreamRequestIDHeaderName(a)
	if header == "" {
		header = "X-Request-Id"
	}
	if ValidateUpstreamRequestIDHeaderExtra(map[string]any{AccountExtraUpstreamRequestIDHeader: header}) != nil {
		return block("billing_header")
	}
	header = http.CanonicalHeaderKey(header)
	evidence, err := json.Marshal([]any{"direct-v3", a.ProxyID, proxyUpdated, a.ID, a.Type, identity, revision, target, header, headers, cfg.Model, cfg.Protocol, g.ID, g.UpdatedAt, channelID, mapping, mapped, a.IsOpenAIPassthroughEnabled(), body})
	if err != nil {
		return block("mapping_error")
	}
	check := func(ctx context.Context, tx *sql.Tx, lock bool) bool {
		var accountLock, channelLock string
		if lock {
			accountLock, channelLock = " FOR SHARE OF a,ag,g NOWAIT", " FOR SHARE NOWAIT"
		}
		var ok bool
		err := tx.QueryRowContext(ctx, `SELECT true FROM accounts a JOIN account_groups ag ON ag.account_id=a.id
 JOIN groups g ON g.id=ag.group_id WHERE a.id=$1 AND g.id=$2 AND a.updated_at=$3 AND g.updated_at=$4
 AND a.deleted_at IS NULL AND g.deleted_at IS NULL AND a.schedulable AND a.status='active' AND g.status='active'
 AND coalesce((SELECT channel_id FROM channel_groups WHERE group_id=g.id),0)=$5`+accountLock, a.ID, g.ID, a.UpdatedAt, g.UpdatedAt, channelID).Scan(&ok)
		if err != nil || !ok {
			return false
		}
		if a.ProxyID != nil {
			err = tx.QueryRowContext(ctx, `SELECT true FROM proxies WHERE id=$1 AND updated_at=$2 AND status='active' AND deleted_at IS NULL
 AND (expires_at IS NULL OR expires_at>$3)`+channelLock, *a.ProxyID, proxyUpdated, deadline).Scan(&ok)
			if err != nil || !ok {
				return false
			}
		}
		if lookup != nil {
			err = tx.QueryRowContext(ctx, `SELECT true FROM channels WHERE id=$1 AND updated_at=$2`+channelLock, channelID, lookup.channel.UpdatedAt).Scan(&ok)
		}
		return err == nil && ok
	}
	route := candy.ProbeRoute{Mapped: mapped, VerifiedAt: verifiedAt, RequestIDHeader: header, Fingerprint: fmt.Sprintf("%x", sha256.Sum256(evidence)),
		Check:         func(ctx context.Context, tx *sql.Tx) bool { return check(ctx, tx, true) },
		CheckSnapshot: func(ctx context.Context, tx *sql.Tx) bool { return check(ctx, tx, false) },
	}
	route.Quote, err = s.priceCandy(ctx, a, cfg, mapped, body)
	if err != nil || route.Quote == nil {
		return block("price")
	}
	if a.IsOpenAIApiKey() && cfg.Identity != "account" {
		key := probeCredential(cfg.Binding, a.ID, route.Fingerprint)
		route.CredentialMatches = func(issuer, subject string) bool {
			return key.Issuer == issuer && key.Subject == subject && key.Token != ""
		}
		if key.Token == "" || strings.TrimSpace(a.GetOpenAIApiKey()) == key.Token {
			route.CredentialMatches = func(string, string) bool { return false }
			return route
		}
		token = key.Token
	}
	route.Send = func(ctx context.Context, correlation string) (candy.ProbeResult, string) {
		transport := s.transport()
		if err := proxyutil.ConfigureTransportProxy(transport, proxyURL); err != nil {
			return candy.ProbeResult{Verdict: "availability", Reason: "plugin"}, ""
		}
		requestHeaders := headers.Clone()
		if a.IsOpenAIApiKey() && cfg.Protocol == "responses" && !isOfficialOpenAIModelsBaseURL(target) {
			// Generate the per-request window ID after computing the route fingerprint.
			applyOpenAICodexProbeHeaders(requestHeaders)
		}
		return sendCandy(ctx, transport, target, token, requestHeaders, header, correlation, cfg.Protocol, mapped, cfg.Effort, body)
	}
	return route
}

type candyCredential struct {
	Account int64  `json:"account_id"`
	Route   string `json:"route_hash"`
	Issuer  string `json:"issuer"`
	Subject string `json:"subject_ref"`
	Token   string `json:"token"`
}

// Only the server's mounted file can supply test credentials. The binding
// selects a map entry, never a path or an environment variable name.
func probeCredential(binding string, account int64, route string) candyCredential {
	path := os.Getenv("CANDY_PROBE_KEYS_FILE")
	if binding == "" || path == "" {
		return candyCredential{}
	}
	raw, err := os.ReadFile(path)
	var keys map[string]candyCredential
	if err != nil || json.Unmarshal(raw, &keys) != nil {
		return candyCredential{}
	}
	k := keys[binding]
	if k.Account != account || k.Route != route || strings.ContainsAny(k.Token, " \r\n\t") {
		return candyCredential{}
	}
	return k
}
