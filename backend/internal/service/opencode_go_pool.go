package service

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"
)

func openCodeGoHeadroom(account *Account, now time.Time) (float64, bool) {
	if !isOpenCodeGoSubscription(account) {
		return .5, false
	}
	keys := OpenCodeGoSchedulingExtraKeys()
	updated := parseSchedulingResetAt(account.Extra[keys[6]])
	if updated == nil || updated.After(now) || now.Sub(*updated) > 6*OpenCodeGoUsageMinFetchInterval {
		return .5, false
	}
	weight, known := 0.0, false
	for index, share := range [...]float64{.15, .35, .50} {
		remaining := .5
		used, ok := cnParseF64(account.Extra[keys[2*index]])
		reset := parseSchedulingResetAt(account.Extra[keys[2*index+1]])
		if ok && used >= 0 && used <= 100 && reset != nil && reset.After(now) {
			remaining, known = 1-used/100, true
		}
		weight += share * remaining
	}
	return math.Max(.05, weight), known
}

func orderOpenCodeGoPool(candidates []openAIAccountCandidateScore, req OpenAIAccountScheduleRequest, now time.Time, seed uint64) ([]openAIAccountCandidateScore, bool) {
	return rankOpenCodeGoPool(candidates, req, now, seed, (*OpenAIGatewayService)(nil).openAIStickyEscapeConfig(), openAILegacyUpstreamRateOrder{})
}

func rankOpenCodeGoPool(candidates []openAIAccountCandidateScore, req OpenAIAccountScheduleRequest, now time.Time, seed uint64, health openAIStickyEscapeConfig, rates openAILegacyUpstreamRateOrder) ([]openAIAccountCandidateScore, bool) {
	if req.Platform != PlatformOpenCodeGo || len(candidates) < 2 {
		return nil, false
	}
	type entry struct {
		openAIAccountCandidateScore
		degraded bool
		rank     float64
	}
	items := make([]entry, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.account == nil {
			continue
		}
		if !isOpenCodeGoSubscription(candidate.account) {
			return nil, false
		}
		candidate.loadKnown = candidate.loadKnown && candidate.loadInfo != nil
		degraded := health.enabled && (candidate.errorRate > health.errorRate || candidate.hasTTFT && candidate.ttft > health.ttftMs)
		items = append(items, entry{openAIAccountCandidateScore: candidate, degraded: degraded})
	}
	if len(items) < 2 {
		return nil, false
	}
	sort.Slice(items, func(left, right int) bool { return items[left].account.ID < items[right].account.ID })
	rng := newOpenAISelectionRNG(seed)
	anyKnown := false
	for index := range items {
		weight, known := openCodeGoHeadroom(items[index].account, now)
		anyKnown = anyKnown || known
		items[index].rank = -math.Log(1-rng.nextFloat64()) / weight
	}
	if !anyKnown {
		return nil, false
	}
	sort.SliceStable(items, func(left, right int) bool {
		first, second := items[left], items[right]
		if first.account.Priority != second.account.Priority {
			return first.account.Priority < second.account.Priority
		}
		if first.degraded != second.degraded {
			return !first.degraded
		}
		if first.loadKnown != second.loadKnown {
			return first.loadKnown
		}
		if first.loadKnown {
			if first.loadInfo.WaitingCount != second.loadInfo.WaitingCount {
				return first.loadInfo.WaitingCount < second.loadInfo.WaitingCount
			}
			if first.loadInfo.LoadRate != second.loadInfo.LoadRate {
				return first.loadInfo.LoadRate < second.loadInfo.LoadRate
			}
		}
		if comparison := rates.compare(first.account, second.account); comparison != 0 {
			return comparison < 0
		}
		if first.rank != second.rank {
			return first.rank < second.rank
		}
		return first.score > second.score
	})
	order := make([]openAIAccountCandidateScore, len(items))
	for index := range items {
		order[index] = items[index].openAIAccountCandidateScore
	}
	return order, true
}

func orderLegacyOpenCodeGoPool(ctx context.Context, req OpenAIAccountScheduleRequest, accounts []*Account, loads map[int64]*AccountLoadInfo, rates openAILegacyUpstreamRateOrder) {
	if req.Platform != PlatformOpenCodeGo || openAICompositePoolActive(ctx) || len(accounts) < 2 {
		return
	}
	pool := make([]openAIAccountCandidateScore, len(accounts))
	for index, account := range accounts {
		if !isOpenCodeGoSubscription(account) {
			return
		}
		load := loads[account.ID]
		pool[index] = openAIAccountCandidateScore{account: account, loadInfo: load, loadKnown: load != nil}
	}
	now, seed := time.Now(), deriveOpenAISelectionSeed(req)
	for start := 0; start < len(pool); {
		end := start + 1
		for end < len(pool) && (!req.RequireCompact || openAICompactSupportTier(accounts[start]) == openAICompactSupportTier(accounts[end])) {
			end++
		}
		var ordered []openAIAccountCandidateScore
		if rates.enabled {
			ordered, _ = rankOpenCodeGoPool(pool[start:end], req, now, seed, openAIStickyEscapeConfig{}, rates)
		} else {
			ordered, _ = orderOpenCodeGoPool(pool[start:end], req, now, seed)
		}
		for index, candidate := range ordered {
			accounts[start+index] = candidate.account
		}
		start = end
	}
}

type openCodeGoOverflowDisabledKey struct{}

func (scheduler *defaultOpenAIAccountScheduler) borrowOrWaitOpenCodeGo(ctx context.Context, req OpenAIAccountScheduleRequest, sticky *Account) (*AccountSelectionResult, error) {
	if peer, err := scheduler.service.tryOpenCodeGoIdlePeer(ctx, req, sticky, nil, scheduler.stats); peer != nil || err != nil {
		return peer, err
	}
	cfg := scheduler.service.schedulingConfig()
	return scheduler.service.newSelectionResult(ctx, req.GroupID, sticky, false, nil, &AccountWaitPlan{
		AccountID:      sticky.ID,
		MaxConcurrency: sticky.Concurrency,
		Timeout:        cfg.StickySessionWaitTimeout,
		MaxWaiting:     cfg.StickySessionMaxWaiting,
	})
}

func (s *OpenAIGatewayService) openCodeGoStickyOverflowEnabled(ctx context.Context) bool {
	if s == nil {
		return false
	}
	fallback := s.schedulingConfig().OpenCodeGoStickyOverflow
	if s.settingService != nil {
		return s.settingService.GetOpenCodeGoStickyOverflow(ctx, fallback)
	}
	return fallback
}

func (s *OpenAIGatewayService) openCodeGoOverflowAllowed(ctx context.Context, req OpenAIAccountScheduleRequest, sticky *Account) bool {
	return s != nil && s.concurrencyService != nil && s.openCodeGoStickyOverflowEnabled(ctx) &&
		req.Platform == PlatformOpenCodeGo && isOpenCodeGoSubscription(sticky) && sticky.Concurrency > 0 &&
		req.GroupID != nil && *req.GroupID > 0 && sticky.matchesSchedulingGroup(req.GroupID) && strings.TrimSpace(req.SessionHash) != "" &&
		req.GuardianParentAccountID <= 0 && !req.DisableStickyEscape && !req.PreserveStickyBinding &&
		(req.PreviousResponseCanMove || strings.TrimSpace(req.PreviousResponseID) == "") && req.StickyPreviousAccountID <= 0 &&
		req.RequiredImageCapability == "" && (req.RequiredTransport == OpenAIUpstreamTransportAny || req.RequiredTransport == OpenAIUpstreamTransportHTTPSSE) &&
		ctx.Value(openCodeGoOverflowDisabledKey{}) == nil && !openAICompositePoolActive(ctx)
}

func (s *OpenAIGatewayService) tryOpenCodeGoIdlePeer(ctx context.Context, req OpenAIAccountScheduleRequest, sticky *Account, candidates []Account, stats *openAIAccountRuntimeStats) (*AccountSelectionResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.openCodeGoOverflowAllowed(ctx, req, sticky) || s.accountRepo == nil {
		return nil, nil
	}
	if candidates == nil {
		var err error
		candidates, err = s.listSchedulableAccounts(ctx, req.GroupID, req.Platform)
		if err != nil {
			return nil, ctx.Err()
		}
	}
	scheduler := &defaultOpenAIAccountScheduler{service: s, stats: stats}
	health := s.openAIStickyEscapeConfig()
	peers := make([]*Account, 0, len(candidates))
	for index := range candidates {
		account := &candidates[index]
		if _, excluded := req.ExcludedIDs[account.ID]; excluded || account.ID == sticky.ID || !isOpenCodeGoSubscription(account) ||
			!account.matchesSchedulingGroup(req.GroupID) || account.Concurrency <= 0 ||
			openAICompatibleAccountEligibilityFailureReason(ctx, account, req.Platform, req.RequestedModel, req.RequireCompact, req.RequiredCapability) != "" {
			continue
		}
		if _, _, _, degraded := scheduler.shouldEscapeStickyAccount(account.ID, health); !degraded {
			peers = append(peers, account)
		}
	}
	if len(peers) == 0 || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	loads, err := s.concurrencyService.GetAccountsLoadBatchFresh(ctx, buildOpenAIAccountLoadRequest(peers))
	if err != nil {
		return nil, ctx.Err()
	}
	idle := peers[:0]
	for _, peer := range peers {
		load := loads[peer.ID]
		if load != nil && load.CurrentConcurrency >= 0 && load.CurrentConcurrency < peer.Concurrency && load.WaitingCount == 0 && load.LoadRate >= 0 && load.LoadRate < 100 {
			idle = append(idle, peer)
		}
	}
	sort.SliceStable(idle, func(left, right int) bool {
		first, second := idle[left], idle[right]
		if first.Priority == second.Priority && loads[first.ID].LoadRate != loads[second.ID].LoadRate {
			return loads[first.ID].LoadRate < loads[second.ID].LoadRate
		}
		return s.isBetterAccount(first, second)
	})
	if req.RequireCompact {
		idle = prioritizeOpenAICompactAccounts(idle)
	}
	orderLegacyOpenCodeGoPool(ctx, req, idle, loads, openAILegacyUpstreamRateOrder{})
	budget := newOpenAISelectionProbeBudget()
	budget.enableLimit()
	for _, peer := range idle {
		if ctx.Err() != nil || budget.acquireExhausted() {
			break
		}
		if budget.wasAttempted(peer.ID) {
			continue
		}
		fresh := s.resolveFreshSchedulableOpenAIAccount(ctx, peer, req.Platform, req.RequestedModel, req.RequireCompact, req.RequiredCapability)
		if fresh == nil {
			continue
		}
		if !budget.recordRecheck() || ctx.Err() != nil {
			break
		}
		if s.schedulerSnapshot == nil {
			fresh, err = s.accountRepo.GetByID(ctx, peer.ID)
			if err != nil || fresh == nil {
				continue
			}
		}
		fresh = s.recheckSelectedOpenAIAccountFromDB(ctx, fresh, req.GroupID, req.Platform, req.RequestedModel, req.RequireCompact, req.RequiredCapability)
		if !isOpenCodeGoSubscription(fresh) || fresh.ID != peer.ID || fresh.Concurrency <= loads[peer.ID].CurrentConcurrency ||
			!fresh.matchesSchedulingGroup(req.GroupID) || !s.openAIAccountMatchesSchedulingGroup(fresh, req.GroupID) ||
			!scheduler.isAccountRequestCompatible(ctx, fresh, req) || !scheduler.isAccountTransportCompatible(fresh, req.RequiredTransport) {
			continue
		}
		if _, err := openCodeGoBoundProxyURL(fresh); err != nil || ctx.Err() != nil {
			continue
		}
		result, attempted, err := scheduler.tryAcquireOpenAIAccountSlot(ctx, fresh.ID, fresh.Concurrency, budget)
		if !attempted || err != nil {
			return nil, ctx.Err()
		}
		if result == nil || !result.Acquired {
			continue
		}
		selection, err := s.newAcquiredSelectionResult(ctx, req.GroupID, fresh, result.ReleaseFunc)
		if err != nil {
			return nil, ctx.Err()
		}
		if ctx.Err() != nil {
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			return nil, ctx.Err()
		}
		selection.OpenCodeGoBorrowed = true
		return selection, nil
	}
	return nil, ctx.Err()
}
