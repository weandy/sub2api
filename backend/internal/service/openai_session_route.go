package service

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/cespare/xxhash/v2"
	"go.uber.org/zap"
)

// OpenAI channel failover contract shared by the scheduler, the upstream error
// classifier and the HTTP/WS handlers. See docs/OPENAI_CHANNEL_FAILOVER_CN.md.

const (
	// openAISessionHoldMinTTL keeps the hold readable past its longest step.
	openAISessionHoldMinTTL = time.Hour
	// openAISessionCooldownDuration is how long an account that refused a
	// session is tried last for that session and model.
	openAISessionCooldownDuration    = 30 * time.Minute
	openAISessionCooldownMaxSessions = 10000
	openAISkippedPriorityLogInterval = time.Minute
)

// openAISessionHoldSteps is how long a session stays on a lower-priority
// account before it may move back. Each failed attempt takes the next step.
var openAISessionHoldSteps = [...]time.Duration{3 * time.Minute, 10 * time.Minute, 30 * time.Minute}

// openAISessionHold marks a temporary binding. The zero value means none.
type openAISessionHold struct {
	until int64 // unix seconds of the earliest move back
	step  int   // 1-based index into openAISessionHoldSteps
}

func newOpenAISessionHold(step int) openAISessionHold {
	step = min(max(step, 1), len(openAISessionHoldSteps))
	return openAISessionHold{until: openAISessionRouteNow().Add(openAISessionHoldSteps[step-1]).Unix(), step: step}
}

func (h openAISessionHold) encode() int64 { return h.until*10 + int64(h.step) }

// decodeOpenAISessionHold treats anything encode cannot have written as no hold.
func decodeOpenAISessionHold(value int64) openAISessionHold {
	hold := openAISessionHold{until: value / 10, step: int(value % 10)}
	if hold.until < 1_000_000_000 || hold.step < 1 || hold.step > len(openAISessionHoldSteps) {
		return openAISessionHold{}
	}
	return hold
}

// openAISessionRouteNow is replaced by tests.
var openAISessionRouteNow = time.Now

type openAIModelStickyKey struct{}

// openAISessionRoute is the per-request routing state of one session and model.
// Selection only records what it saw here; the binding is written on success.
type openAISessionRoute struct {
	sessionHash string
	modelHash   string

	mu     sync.Mutex
	pinned bool

	loaded    bool
	group     int64
	binding   int64 // model binding at the first read, 0 when absent
	current   int64 // model binding at the latest read, 0 when absent
	sticky    int64 // latest effective account, including the session fallback
	inherited bool  // sticky came from the session fallback

	holdKnown   bool
	holdRaw     int64 // stored value, 0 when absent
	hold        openAISessionHold
	holdExpired bool // the hold was already over when this request read it

	selecting bool // reuse the first binding read until the selection ends
	read      bool

	modelOnly       bool          // A different model cannot displace the shared session preference.
	preserveBinding bool          // a request-local rejection must not move a shared preference
	failed          map[int64]int // accounts that failed this request -> priority
	skipped         map[int64]int // accounts skipped for a temporary reason -> priority
	spillover       bool          // the selected account serves this request only
	returned        bool          // this request already tried to move back
}

// WithOpenAIModelStickySession installs the routing state for one session and
// model. A ctx already carrying the same session and model is returned as is.
func WithOpenAIModelStickySession(ctx context.Context, platform, sessionHash, model string) context.Context {
	model = strings.TrimSpace(model)
	if platform != PlatformOpenAI || sessionHash == "" || model == "" || preserveOpenAIGuardianParentBinding(ctx, sessionHash) {
		return ctx
	}
	modelHash := fmt.Sprintf("%016x", xxhash.Sum64String(model))
	next := &openAISessionRoute{sessionHash: sessionHash, modelHash: modelHash}
	if route := openAISessionRouteFor(ctx, sessionHash); route != nil {
		if route.modelHash == modelHash {
			return ctx
		}
		// A model change on a pinned replacement is not a fresh selection.
		route.mu.Lock()
		next.preserveBinding = route.preserveBinding
		route.mu.Unlock()
	}
	return context.WithValue(ctx, openAIModelStickyKey{}, next)
}

func openAISessionRouteFromContext(ctx context.Context) *openAISessionRoute {
	if ctx == nil {
		return nil
	}
	route, _ := ctx.Value(openAIModelStickyKey{}).(*openAISessionRoute)
	return route
}

// openAISessionRouteFor returns the routing state only when it describes
// sessionHash: a guardian parent lookup runs with its child's ctx.
func openAISessionRouteFor(ctx context.Context, sessionHash string) *openAISessionRoute {
	if route := openAISessionRouteFromContext(ctx); route != nil && route.sessionHash == sessionHash {
		return route
	}
	return nil
}

func (r *openAISessionRoute) bindingKey() string {
	return "openai:model:" + r.modelHash + ":" + r.sessionHash
}

func (r *openAISessionRoute) holdKey() string {
	return "openai:hold:" + r.modelHash + ":" + r.sessionHash
}

// sessionHoldKey carries the hold of the session's last successful account, so
// a new model that inherits this account also moves back later.
func (r *openAISessionRoute) sessionHoldKey() string { return "openai:hold:" + r.sessionHash }

// WithOpenAISessionRoutePinned marks a request whose history may only be
// readable by its current channel, so it never moves back proactively.
// Call it after WithOpenAIModelStickySession; without that state it is a no-op.
func WithOpenAISessionRoutePinned(ctx context.Context) context.Context {
	if route := openAISessionRouteFromContext(ctx); route != nil {
		route.mu.Lock()
		route.pinned = true
		route.mu.Unlock()
	}
	return ctx
}

// markOpenAISessionSpillover keeps the current binding: the account chosen next
// only absorbs a short burst of the bound account.
func markOpenAISessionSpillover(ctx context.Context) {
	if route := openAISessionRouteFromContext(ctx); route != nil {
		route.mu.Lock()
		route.spillover = true
		route.mu.Unlock()
	}
}

// readOpenAISessionRoute returns the account this session and model should stay
// on: the model binding, else the session's last successful account.
func (s *OpenAIGatewayService) readOpenAISessionRoute(ctx context.Context, groupID *int64, route *openAISessionRoute) (int64, error) {
	group := derefGroupID(groupID)
	route.mu.Lock()
	defer route.mu.Unlock()
	if !route.read || route.group != group {
		current, err := s.cache.GetSessionAccountID(ctx, group, route.bindingKey())
		if err != nil && !errors.Is(err, ErrStickySessionNotFound) {
			return 0, err
		}
		sticky := current
		if current <= 0 {
			current = 0
			if sticky, err = s.readSessionAccountID(ctx, groupID, route.sessionHash); err != nil || sticky < 0 {
				sticky = 0
			}
		}
		if !route.loaded || route.group != group {
			route.loaded, route.group, route.binding = true, group, current
		}
		if route.sticky != sticky {
			route.holdKnown = false
		}
		route.current, route.sticky, route.inherited = current, sticky, current == 0 && sticky > 0
		route.read = route.selecting
	}
	if s.openaiSessionRoutes.cooled(route.cooldownKey(group), route.sticky) {
		return 0, nil
	}
	return route.sticky, nil
}

// loadHoldLocked reads when a temporary binding may move back, once per request:
// whether the hold is over is judged when the request first sees it.
func (s *OpenAIGatewayService) loadHoldLocked(ctx context.Context, route *openAISessionRoute) {
	if route.holdKnown {
		return
	}
	route.holdRaw, route.hold, route.holdExpired, route.holdKnown = 0, openAISessionHold{}, false, true
	if route.sticky <= 0 {
		return
	}
	key := route.holdKey()
	if route.inherited {
		key = route.sessionHoldKey()
	}
	if raw, err := s.cache.GetSessionAccountID(ctx, route.group, key); err == nil && raw > 0 {
		route.holdRaw, route.hold = raw, decodeOpenAISessionHold(raw)
		route.holdExpired = route.hold.step > 0 && openAISessionRouteNow().Unix() >= route.hold.until
	}
}

// dropGoneOpenAISessionBinding removes a binding whose account can no longer
// serve the session at all and reports whether it did. Temporary conditions
// keep it: a success elsewhere replaces it.
func (s *OpenAIGatewayService) dropGoneOpenAISessionBinding(ctx context.Context, groupID *int64, sessionHash string, account *Account, platform, requestedModel string) bool {
	route := openAISessionRouteFor(ctx, sessionHash)
	if route == nil || account == nil {
		return false
	}
	expired := account.AutoPauseOnExpired && account.ExpiresAt != nil && !time.Now().Before(*account.ExpiresAt)
	if account.IsActive() && account.Schedulable && !expired &&
		s.openAIAccountMatchesSchedulingGroup(account, groupID) &&
		openAISchedulingPlatformMatchesAccount(ctx, account, platform) {
		if !openAISchedulingModelSupported(ctx, account, requestedModel, false) {
			route.mu.Lock()
			route.modelOnly = true
			route.mu.Unlock()
		}
		return false
	}
	if err := s.compareAndDeleteSessionAccountID(ctx, derefGroupID(groupID), route.bindingKey(), account.ID); err != nil {
		logger.FromContext(ctx).Warn("openai.drop_session_binding_failed", zap.Int64("account_id", account.ID), zap.Error(err))
	}
	return true
}

func (s *OpenAIGatewayService) compareAndDeleteSessionAccountID(ctx context.Context, group int64, key string, accountID int64) error {
	if cache, ok := s.cache.(GatewayStickySessionRollbackCache); ok {
		_, err := cache.CompareAndRollbackSessionAccountID(ctx, group, key, accountID, 0, s.openAIWSSessionStickyTTL())
		return err
	}
	if current, err := s.cache.GetSessionAccountID(ctx, group, key); err != nil || current != accountID {
		return nil
	}
	return s.cache.DeleteSessionAccountID(ctx, group, key)
}

func (s *OpenAIGatewayService) compareAndBindSessionAccountID(ctx context.Context, group int64, key string, accountID int64, replaceable []int64, ttl time.Duration) (bool, error) {
	if cache, ok := s.cache.(GatewayStickySessionCompareCache); ok {
		return cache.CompareAndBindSessionAccountID(ctx, group, key, accountID, replaceable, ttl)
	}
	current, err := s.cache.GetSessionAccountID(ctx, group, key)
	if err != nil && !errors.Is(err, ErrStickySessionNotFound) {
		return false, err
	}
	if current > 0 && current != accountID && !slices.Contains(replaceable, current) {
		return false, nil
	}
	return true, s.cache.SetSessionAccountID(ctx, group, key, accountID, ttl)
}

// NoteOpenAISessionFailover records that account failed the current request.
// Deterministic refusals also cool the account for this session and model.
// The ctx must carry the scope installed by WithOpenAIModelStickySession.
func (s *OpenAIGatewayService) NoteOpenAISessionFailover(ctx context.Context, groupID *int64, account *Account, failure *UpstreamFailoverError) {
	route := openAISessionRouteFromContext(ctx)
	if s == nil || route == nil || account == nil {
		return
	}
	route.mu.Lock()
	if route.failed == nil {
		route.failed = make(map[int64]int)
	}
	if failure != nil && failure.Reason.isolatesRelayAttempt() {
		route.preserveBinding = true
	}
	route.failed[account.ID] = account.Priority
	route.mu.Unlock()
	if failure.IsOpenAIHistoryRejected() || failure.IsOpenAIContextExceeded() {
		s.openaiSessionRoutes.cool(route.cooldownKey(derefGroupID(groupID)), account.ID)
	}
}

// ConfirmOpenAISessionRoute remembers the channel that completed the request.
// It is called after every successful forward, including after a switch.
func (s *OpenAIGatewayService) ConfirmOpenAISessionRoute(ctx context.Context, groupID *int64, account *Account, result *OpenAIForwardResult, forwardErr error) error {
	if s == nil || s.cache == nil || account == nil || account.ID <= 0 || forwardErr != nil || result == nil || result.ClientDisconnect || ctx.Err() != nil {
		return nil
	}
	route := openAISessionRouteFromContext(ctx)
	if route == nil || preserveOpenAIGuardianParentBinding(ctx, route.sessionHash) {
		return nil
	}
	switch result.UpstreamTerminalEvent {
	case "", "response.completed", "response.done":
	default:
		return nil
	}
	group := derefGroupID(groupID)
	route.mu.Lock()
	if route.preserveBinding {
		route.failed, route.skipped, route.spillover, route.returned = nil, nil, false, false
		// A WS connection can keep using this replacement in later turns.
		// The original selection is not authority to replace a shared binding.
		route.loaded, route.read, route.selecting = false, false, false
		route.mu.Unlock()
		return nil
	}
	route.mu.Unlock()
	s.openaiSessionRoutes.warm(route.cooldownKey(group), account.ID)

	// A websocket turn may reach here without a selection of its own. Its read
	// only tells what is bound now; it does not allow replacing that binding.
	route.mu.Lock()
	selected := route.loaded && route.group == group
	route.mu.Unlock()
	if !selected {
		if _, err := s.readOpenAISessionRoute(ctx, groupID, route); err != nil {
			return err
		}
	}

	route.mu.Lock()
	defer route.mu.Unlock()
	if _, stickyFailed := route.failed[route.sticky]; route.spillover && !route.modelOnly && route.sticky > 0 && route.sticky != account.ID && !stickyFailed {
		return nil
	}
	var replaceable []int64
	if selected && route.binding > 0 {
		replaceable = append(replaceable, route.binding)
	}
	higherFailed := false
	for id, priority := range route.failed {
		replaceable = append(replaceable, id)
		higherFailed = higherFailed || (id != account.ID && priority < account.Priority)
	}
	higherSkipped := false
	for id, priority := range route.skipped {
		higherSkipped = higherSkipped || (id != account.ID && priority < account.Priority)
	}

	ttl := s.openAIWSSessionStickyTTL()
	bound, err := s.compareAndBindSessionAccountID(ctx, group, route.bindingKey(), account.ID, replaceable, ttl)
	if err != nil {
		return err
	}
	if bound {
		moved := route.current != account.ID
		temporary := higherFailed || (moved && higherSkipped)
		s.loadHoldLocked(ctx, route)
		hold := route.hold
		switch {
		case temporary && hold.step == 0:
			hold = newOpenAISessionHold(1)
		case higherFailed && route.holdExpired:
			// Only a failed attempt to move back takes the next step.
			step := hold.step
			if route.returned || !moved {
				step++
			}
			hold = newOpenAISessionHold(step)
		case !temporary && moved && !(route.inherited && route.sticky == account.ID):
			hold = openAISessionHold{}
		}
		if hold.step > 0 {
			// Replacing only the value this request read lets concurrent failures
			// advance the step once.
			var read []int64
			if route.holdRaw > 0 {
				read = []int64{route.holdRaw}
			}
			holdTTL := ttl
			if holdTTL < openAISessionHoldMinTTL {
				holdTTL = openAISessionHoldMinTTL
			}
			var written bool
			if written, err = s.compareAndBindSessionAccountID(ctx, group, route.holdKey(), hold.encode(), read, holdTTL); written && err == nil {
				err = s.cache.SetSessionAccountID(ctx, group, route.sessionHoldKey(), hold.encode(), holdTTL)
			}
		} else if moved && route.sticky > 0 {
			err = errors.Join(
				s.cache.DeleteSessionAccountID(ctx, group, route.holdKey()),
				s.cache.DeleteSessionAccountID(ctx, group, route.sessionHoldKey()),
			)
		}
		// Later turns of the same connection start from this success.
		route.binding, route.current, route.sticky, route.inherited = account.ID, account.ID, account.ID, false
		route.holdKnown = false
		route.failed, route.skipped, route.spillover, route.returned = nil, nil, false, false
	}
	if route.modelOnly {
		return err
	}
	return errors.Join(err, s.writeSessionAccountID(ctx, groupID, route.sessionHash, account.ID, ttl))
}

// selectWithOpenAISessionRoute wraps one selection: a due temporary binding may
// move back first, and better accounts that were skipped are recorded.
func (s *OpenAIGatewayService) selectWithOpenAISessionRoute(ctx context.Context, route *openAISessionRoute, req OpenAIAccountScheduleRequest, selectAccount func() (*AccountSelectionResult, OpenAIAccountScheduleDecision, error)) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	route.mu.Lock()
	route.selecting, route.read = true, false
	route.pinned = route.pinned || strings.TrimSpace(req.PreviousResponseID) != ""
	route.mu.Unlock()
	defer func() {
		route.mu.Lock()
		route.selecting, route.read = false, false
		route.mu.Unlock()
	}()
	// Read up front: layers that pick an account by other means never look at
	// the binding, yet their success has to replace it.
	stickyID, _ := s.getStickySessionAccountID(ctx, req.GroupID, req.SessionHash)

	var selection *AccountSelectionResult
	var decision OpenAIAccountScheduleDecision
	var err error
	_, guardian := openAIGuardianParentAffinityFromContext(ctx)
	if stickyID > 0 && !guardian && !openAIImageSizeSpilloverPass(ctx) {
		selection = s.tryOpenAISessionReturn(ctx, route, stickyID, req)
	}
	if selection != nil {
		decision = OpenAIAccountScheduleDecision{
			Layer:               openAIAccountScheduleLayerLoadBalance,
			SelectedAccountID:   selection.Account.ID,
			SelectedAccountType: selection.Account.Type,
		}
	} else if selection, decision, err = selectAccount(); err != nil {
		return selection, decision, err
	}
	if selection != nil && selection.Account != nil && decision.Layer == openAIAccountScheduleLayerLoadBalance &&
		!decision.StickySessionHit && !decision.StickyPreviousHit {
		s.noteSkippedOpenAIPriority(ctx, route, req, selection.Account)
	}
	return selection, decision, nil
}

// tryOpenAISessionReturn moves a session whose temporary binding is due back to
// a strictly higher-priority account that can take the request right now.
// A nil result means the session stays where it is.
func (s *OpenAIGatewayService) tryOpenAISessionReturn(ctx context.Context, route *openAISessionRoute, stickyID int64, req OpenAIAccountScheduleRequest) *AccountSelectionResult {
	route.mu.Lock()
	_, failed := route.failed[stickyID]
	_, excluded := req.ExcludedIDs[stickyID]
	s.loadHoldLocked(ctx, route)
	due := route.holdExpired && !failed && !excluded && !route.pinned && !route.returned
	route.mu.Unlock()
	if !due || s.checkChannelPricingRestriction(ctx, req.GroupID, req.RequestedModel) {
		return nil
	}
	sticky, err := s.getSchedulableAccount(ctx, stickyID)
	if err != nil || sticky == nil {
		return nil
	}
	accounts, err := s.listSchedulableAccounts(ctx, req.GroupID, req.Platform)
	if err != nil {
		return nil
	}
	if ids, ok := s.excludeCooledOpenAIAccounts(ctx, req.GroupID, req.ExcludedIDs); ok {
		req.ExcludedIDs = ids
	}
	scheduler := &defaultOpenAIAccountScheduler{service: s}
	usable := func(account *Account) bool {
		return account != nil && account.Priority < sticky.Priority &&
			(!req.RequireCompact || openAICompactSupportTier(account) >= max(openAICompactSupportTier(sticky), 1)) &&
			scheduler.isAccountTransportCompatible(account, req.RequiredTransport) &&
			scheduler.isAccountRequestCompatible(ctx, account, req)
	}
	candidates := make([]*Account, 0, len(accounts))
	for i := range accounts {
		account := &accounts[i]
		if _, excluded := req.ExcludedIDs[account.ID]; excluded || account.Priority >= sticky.Priority {
			continue
		}
		account = s.resolveFreshSchedulableOpenAIAccount(ctx, account, req.Platform, req.RequestedModel, false, req.RequiredCapability)
		if usable(account) {
			candidates = append(candidates, account)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	loads := s.openAIAccountLoads(ctx, candidates)
	candidates = slices.DeleteFunc(candidates, func(account *Account) bool { return openAIAccountFull(account, loads[account.ID]) })
	sortAccountsByPriorityAndLastUsed(candidates, false)
	loadRate := func(account *Account) int {
		if load := loads[account.ID]; load != nil {
			return load.LoadRate
		}
		return 0
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Priority != candidates[j].Priority {
			return candidates[i].Priority < candidates[j].Priority
		}
		return loadRate(candidates[i]) < loadRate(candidates[j])
	})
	for _, account := range candidates {
		account = s.recheckSelectedOpenAIAccountFromDB(ctx, account, req.GroupID, req.Platform, req.RequestedModel, req.RequireCompact, req.RequiredCapability)
		if !usable(account) {
			continue
		}
		result, err := s.tryAcquireAccountSlot(ctx, account.ID, account.Concurrency)
		if err != nil || result == nil || !result.Acquired {
			continue
		}
		selection, err := s.newAcquiredSelectionResult(ctx, req.GroupID, account, result.ReleaseFunc)
		if err != nil {
			continue
		}
		route.mu.Lock()
		route.returned = true
		route.mu.Unlock()
		return selection
	}
	return nil
}

func (s *OpenAIGatewayService) openAIAccountLoads(ctx context.Context, accounts []*Account) map[int64]*AccountLoadInfo {
	if s.concurrencyService == nil {
		return nil
	}
	loads, err := s.concurrencyService.GetAccountsLoadBatch(ctx, buildOpenAIAccountLoadRequest(accounts))
	if err != nil {
		return nil
	}
	return loads
}

func openAIAccountFull(account *Account, load *AccountLoadInfo) bool {
	return load != nil && (load.LoadRate >= 100 || (account.Concurrency > 0 && load.CurrentConcurrency >= account.Concurrency))
}

// noteSkippedOpenAIPriority records accounts with a better priority than the
// selected one that are only temporarily unavailable. They make the resulting
// binding temporary.
func (s *OpenAIGatewayService) noteSkippedOpenAIPriority(ctx context.Context, route *openAISessionRoute, req OpenAIAccountScheduleRequest, selected *Account) {
	var full []*Account
	skipped := make(map[*Account]string)
	for _, account := range s.configuredOpenAIAccounts(ctx, req.GroupID, req.Platform) {
		if account == nil || account.Priority >= selected.Priority {
			continue
		}
		if _, excluded := req.ExcludedIDs[account.ID]; excluded {
			continue
		}
		reason, eligible := s.openAITemporarySkipReason(ctx, route, account, req)
		if reason != "" {
			skipped[account] = reason
		} else if eligible {
			full = append(full, account)
		}
	}
	if len(full) > 0 {
		loads := s.openAIAccountLoads(ctx, full)
		for _, account := range full {
			if openAIAccountFull(account, loads[account.ID]) {
				skipped[account] = "capacity_full"
			}
		}
	}
	if len(skipped) == 0 {
		return
	}
	route.mu.Lock()
	if route.skipped == nil {
		route.skipped = make(map[int64]int, len(skipped))
	}
	for account := range skipped {
		route.skipped[account.ID] = account.Priority
	}
	route.mu.Unlock()

	reasons := make([]string, 0, len(skipped))
	for account, reason := range skipped {
		if entry := fmt.Sprintf("%d:%s", account.ID, reason); s.openaiSessionRoutes.shouldLogSkip(entry) {
			reasons = append(reasons, entry)
		}
	}
	if len(reasons) == 0 {
		return
	}
	sort.Strings(reasons)
	logger.FromContext(ctx).Info("openai.higher_priority_skipped",
		zap.Int64("group_id", derefGroupID(req.GroupID)),
		zap.String("model", req.RequestedModel),
		zap.Int64("selected_account_id", selected.ID),
		zap.Int("selected_priority", selected.Priority),
		zap.Strings("skipped", reasons),
	)
}

// configuredOpenAIAccounts returns the group's pool including accounts under a
// timed block, which the ordinary listing already hides.
func (s *OpenAIGatewayService) configuredOpenAIAccounts(ctx context.Context, groupID *int64, platform string) []*Account {
	if snapshot := s.schedulerSnapshot; snapshot != nil && snapshot.cache != nil && !openAICompositePoolActive(ctx) {
		bucket := snapshot.bucketFor(groupID, platform, snapshot.resolveMode(platform, false))
		if accounts, hit, err := snapshot.cache.GetSnapshot(ctx, bucket); err == nil && hit {
			if s.cfg.SimpleModeGroupIsolationEnabled() {
				accounts = slices.DeleteFunc(accounts, func(a *Account) bool { return !a.matchesSchedulingGroup(groupID) })
			}
			return accounts
		}
	}
	listed, err := s.listSchedulableAccounts(ctx, groupID, platform)
	if err != nil {
		return nil
	}
	accounts := make([]*Account, len(listed))
	for i := range listed {
		accounts[i] = &listed[i]
	}
	return accounts
}

// openAITemporarySkipReason names why an account that could serve the request
// cannot do so right now. Permanent mismatches return ("", false).
func (s *OpenAIGatewayService) openAITemporarySkipReason(ctx context.Context, route *openAISessionRoute, account *Account, req OpenAIAccountScheduleRequest) (reason string, eligible bool) {
	scheduler := &defaultOpenAIAccountScheduler{service: s}
	if !account.IsActive() || !account.Schedulable ||
		!openAISchedulingPlatformMatchesAccount(ctx, account, req.Platform) ||
		!openAISchedulingModelSupported(ctx, account, req.RequestedModel, req.RequireCompact) ||
		!accountSupportsOpenAICapabilities(account, req.RequiredCapability, req.RequiredImageCapability) ||
		!scheduler.isAccountTransportCompatible(account, req.RequiredTransport) ||
		(req.RequirePrivacySet && !account.IsPrivacySet()) ||
		(req.RequireCompact && openAICompactSupportTier(account) == 0) {
		return "", false
	}
	if s.isOpenAIAccountBlockedBySchedulingThreshold(ctx, account) {
		return "scheduling_threshold", false
	}
	now := time.Now()
	switch {
	case account.RateLimitResetAt != nil && now.Before(*account.RateLimitResetAt):
		reason = "rate_limited"
	case account.OverloadUntil != nil && now.Before(*account.OverloadUntil):
		reason = "overloaded"
	case account.TempUnschedulableUntil != nil && now.Before(*account.TempUnschedulableUntil):
		reason = "temp_unschedulable"
	}
	// Look behind the timed block: an account that stays unusable after it is
	// not a temporary skip.
	open := *account
	open.RateLimitResetAt, open.OverloadUntil, open.TempUnschedulableUntil = nil, nil, nil
	if !open.IsSchedulable() {
		if open.SupportsAccountQuota() && open.IsQuotaExceeded() {
			return "quota_exceeded", false
		}
		return "", false
	}
	if reason != "" {
		return reason, false
	}
	if compatible, veto := scheduler.isAccountRequestCompatibleReason(ctx, account, req); !compatible {
		switch {
		case veto == "runtime_blocked", veto == "proxy_stream_quarantined", veto == "shadow_parent_unhealthy",
			strings.HasPrefix(veto, "quota_"), strings.HasPrefix(veto, "profit_"):
			return veto, false
		}
		return "", false
	}
	if !account.IsSchedulableForModelWithContext(ctx, req.RequestedModel) {
		return "model_rate_limited", false
	}
	if s.openaiSessionRoutes.cooled(route.cooldownKey(derefGroupID(req.GroupID)), account.ID) {
		return "session_cooldown", false
	}
	return "", true
}

// excludeCooledOpenAIAccounts adds the accounts cooled for this session to
// excluded. ok is false when there is nothing to add. Callers retry with the
// original set, so a cooled account is tried last instead of never.
func (s *OpenAIGatewayService) excludeCooledOpenAIAccounts(ctx context.Context, groupID *int64, excluded map[int64]struct{}) (map[int64]struct{}, bool) {
	route := openAISessionRouteFromContext(ctx)
	if route == nil {
		return nil, false
	}
	ids := s.openaiSessionRoutes.cooledIDs(route.cooldownKey(derefGroupID(groupID)))
	ids = slices.DeleteFunc(ids, func(id int64) bool { _, ok := excluded[id]; return ok })
	if len(ids) == 0 {
		return nil, false
	}
	merged := cloneExcludedAccountIDs(excluded)
	if merged == nil {
		merged = make(map[int64]struct{}, len(ids))
	}
	for _, id := range ids {
		merged[id] = struct{}{}
	}
	return merged, true
}

func isOpenAINoAvailableAccountError(err error) bool {
	return errors.Is(err, ErrNoAvailableAccounts) || errors.Is(err, ErrNoAvailableCompactAccounts)
}

type openAISessionCooldownKey struct {
	group     int64
	modelHash string
	session   string
}

func (r *openAISessionRoute) cooldownKey(group int64) openAISessionCooldownKey {
	return openAISessionCooldownKey{group: group, modelHash: r.modelHash, session: r.sessionHash}
}

type openAISessionCooldown struct {
	key   openAISessionCooldownKey
	until map[int64]time.Time
}

// openAISessionRouteStore keeps session cooldowns in process, evicting the
// session cooled longest ago when full. The zero value is ready to use.
type openAISessionRouteStore struct {
	mu       sync.Mutex
	sessions map[openAISessionCooldownKey]*list.Element
	order    list.List // most recently cooled first
	skipLogs sync.Map  // "account:reason" -> time.Time of the last log
}

func (c *openAISessionRouteStore) cool(key openAISessionCooldownKey, accountID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessions == nil {
		c.sessions = make(map[openAISessionCooldownKey]*list.Element)
	}
	now := openAISessionRouteNow()
	element := c.sessions[key]
	if element == nil {
		element = c.order.PushFront(&openAISessionCooldown{key: key, until: make(map[int64]time.Time, 1)})
		c.sessions[key] = element
	}
	c.order.MoveToFront(element)
	openAISessionCooldownOf(element).until[accountID] = now.Add(openAISessionCooldownDuration)
	for oldest := c.order.Back(); oldest != nil && oldest != element; oldest = c.order.Back() {
		if c.order.Len() <= openAISessionCooldownMaxSessions && !openAISessionCooldownOf(oldest).expired(now) {
			break
		}
		c.removeLocked(oldest)
	}
}

func openAISessionCooldownOf(element *list.Element) *openAISessionCooldown {
	entry, _ := element.Value.(*openAISessionCooldown)
	return entry
}

func (e *openAISessionCooldown) expired(now time.Time) bool {
	for _, until := range e.until {
		if now.Before(until) {
			return false
		}
	}
	return true
}

func (c *openAISessionRouteStore) removeLocked(element *list.Element) {
	delete(c.sessions, openAISessionCooldownOf(element).key)
	c.order.Remove(element)
}

// warm ends the cooldown of an account that just served the session.
func (c *openAISessionRouteStore) warm(key openAISessionCooldownKey, accountID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element := c.sessions[key]; element != nil {
		entry := openAISessionCooldownOf(element)
		if delete(entry.until, accountID); len(entry.until) == 0 {
			c.removeLocked(element)
		}
	}
}

func (c *openAISessionRouteStore) cooledIDs(key openAISessionCooldownKey) []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	element := c.sessions[key]
	if element == nil {
		return nil
	}
	var ids []int64
	now := openAISessionRouteNow()
	for id, until := range openAISessionCooldownOf(element).until {
		if now.Before(until) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (c *openAISessionRouteStore) cooled(key openAISessionCooldownKey, accountID int64) bool {
	return accountID > 0 && slices.Contains(c.cooledIDs(key), accountID)
}

func (c *openAISessionRouteStore) shouldLogSkip(entry string) bool {
	now := openAISessionRouteNow()
	last, loaded := c.skipLogs.LoadOrStore(entry, now)
	if !loaded {
		return true
	}
	lastAt, _ := last.(time.Time)
	return now.Sub(lastAt) >= openAISkippedPriorityLogInterval && c.skipLogs.CompareAndSwap(entry, last, now)
}
