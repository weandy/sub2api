//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// sessionRouteTestCache adds the compare operations of the production cache.
type sessionRouteTestCache struct {
	schedulerTestGatewayCache
	gets int
	err  error
}

func (c *sessionRouteTestCache) GetSessionAccountID(ctx context.Context, groupID int64, key string) (int64, error) {
	c.gets++
	if c.err != nil {
		return 0, c.err
	}
	return c.schedulerTestGatewayCache.GetSessionAccountID(ctx, groupID, key)
}

func (c *sessionRouteTestCache) CompareAndBindSessionAccountID(ctx context.Context, groupID int64, key string, accountID int64, replaceable []int64, ttl time.Duration) (bool, error) {
	if c.err != nil {
		return false, c.err
	}
	if current := c.sessionBindings[key]; current != 0 && current != accountID {
		allowed := false
		for _, id := range replaceable {
			allowed = allowed || id == current
		}
		if !allowed {
			return false, nil
		}
	}
	return true, c.SetSessionAccountID(ctx, groupID, key, accountID, ttl)
}

func (c *sessionRouteTestCache) CompareAndRollbackSessionAccountID(ctx context.Context, groupID int64, key string, expected, restore int64, ttl time.Duration) (bool, error) {
	if c.sessionBindings[key] != expected {
		return false, nil
	}
	if restore > 0 {
		return true, c.SetSessionAccountID(ctx, groupID, key, restore, ttl)
	}
	return true, c.DeleteSessionAccountID(ctx, groupID, key)
}

const (
	sessionRouteTestGroup   = int64(7100)
	sessionRouteTestSession = "session"
	sessionRouteTestModel   = "model-a"
	sessionRouteOtherModel  = "model-b"
)

type sessionRouteHarness struct {
	t        *testing.T
	svc      *OpenAIGatewayService
	cache    *sessionRouteTestCache
	accounts []Account
	full     map[int64]bool // account ID -> slot can be acquired
	loads    map[int64]*AccountLoadInfo
	now      time.Time
}

func sessionRouteTestAccount(id int64, priority int) Account {
	return Account{
		ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Concurrency: 1, Priority: priority, GroupIDs: []int64{sessionRouteTestGroup},
		Credentials: map[string]any{"model_mapping": map[string]any{
			sessionRouteTestModel: sessionRouteTestModel, sessionRouteOtherModel: sessionRouteOtherModel,
		}},
	}
}

// forEachSessionRouteScheduler runs fn on every selection path.
func forEachSessionRouteScheduler(t *testing.T, priorities []int, fn func(h *sessionRouteHarness)) {
	t.Helper()
	for _, mode := range []string{"load_aware", "load_error", "priority_lru", "advanced"} {
		t.Run(mode, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
			h := &sessionRouteHarness{
				t: t, cache: &sessionRouteTestCache{}, now: time.Now(),
				full: map[int64]bool{}, loads: map[int64]*AccountLoadInfo{},
			}
			openAISessionRouteNow = func() time.Time { return h.now }
			t.Cleanup(func() { openAISessionRouteNow = time.Now })
			for i, priority := range priorities {
				h.accounts = append(h.accounts, sessionRouteTestAccount(int64(i+1), priority))
			}
			concurrency := schedulerTestConcurrencyCache{acquireResults: h.full, loadMap: h.loads}
			cfg := newSchedulerTestSubscriptionPriorityConfig()
			cfg.Gateway.Scheduling = config.GatewaySchedulingConfig{
				LoadBatchEnabled: mode != "priority_lru", StickySessionMaxWaiting: 3, FallbackMaxWaiting: 10,
				StickySessionWaitTimeout: time.Second, FallbackWaitTimeout: time.Second,
			}
			if mode == "load_error" {
				concurrency.loadBatchErr = errors.New("load unavailable")
			}
			h.svc = &OpenAIGatewayService{
				accountRepo: schedulerTestOpenAIAccountRepo{accounts: h.accounts}, cache: h.cache, cfg: cfg,
				concurrencyService: NewConcurrencyService(concurrency),
			}
			if mode == "advanced" {
				h.svc.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true")
				require.True(t, h.svc.isOpenAIAdvancedSchedulerEnabled(context.Background()))
			}
			fn(h)
		})
	}
}

func (h *sessionRouteHarness) route(session, model string) context.Context {
	return WithOpenAIModelStickySession(context.Background(), PlatformOpenAI, session, model)
}

func (h *sessionRouteHarness) selectOn(ctx context.Context, previousResponseID, session, model string, excluded map[int64]struct{}) *Account {
	h.t.Helper()
	group := sessionRouteTestGroup
	selection, _, err := h.svc.SelectAccountWithScheduler(ctx, &group, previousResponseID, session, model, excluded, OpenAIUpstreamTransportAny, false)
	require.NoError(h.t, err)
	require.NotNil(h.t, selection)
	releaseLegacySchedulerDecisionSelection(selection)
	require.NoError(h.t, h.svc.BindStickySessionAfterProfitAdmission(ctx, &group, session, selection.Account.ID))
	return selection.Account
}

func (h *sessionRouteHarness) confirm(ctx context.Context, account *Account) {
	h.t.Helper()
	group := sessionRouteTestGroup
	require.NoError(h.t, h.svc.ConfirmOpenAISessionRoute(ctx, &group, account, &OpenAIForwardResult{}, nil))
}

// serve mimics the handler loop and returns the accounts tried in order; the
// last one succeeded.
func (h *sessionRouteHarness) serve(ctx context.Context, session, model string, failures map[int64]*UpstreamFailoverError) []int64 {
	h.t.Helper()
	group := sessionRouteTestGroup
	excluded := map[int64]struct{}{}
	var tried []int64
	for {
		account := h.selectOn(ctx, "", session, model, excluded)
		tried = append(tried, account.ID)
		failure := failures[account.ID]
		if failure == nil {
			h.confirm(ctx, account)
			return tried
		}
		h.svc.NoteOpenAISessionFailover(ctx, &group, account, failure)
		excluded[account.ID] = struct{}{}
	}
}

func (h *sessionRouteHarness) request(failures map[int64]*UpstreamFailoverError) []int64 {
	h.t.Helper()
	return h.serve(h.route(sessionRouteTestSession, sessionRouteTestModel), sessionRouteTestSession, sessionRouteTestModel, failures)
}

func (h *sessionRouteHarness) binding(model string) int64 {
	return h.cache.sessionBindings[openAISessionRouteFromContext(h.route(sessionRouteTestSession, model)).bindingKey()]
}

func (h *sessionRouteHarness) hold(model string) int64 {
	return h.cache.sessionBindings[openAISessionRouteFromContext(h.route(sessionRouteTestSession, model)).holdKey()]
}

// requireHold checks the step and that it started now.
func (h *sessionRouteHarness) requireHold(step int) {
	h.t.Helper()
	require.Equal(h.t, openAISessionHold{until: h.now.Add(openAISessionHoldSteps[step-1]).Unix(), step: step}, decodeOpenAISessionHold(h.hold(sessionRouteTestModel)))
}

var (
	sessionRouteUnavailable = &UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable}
	sessionRouteHistory     = &UpstreamFailoverError{StatusCode: http.StatusConflict, Reason: OpenAIHistoryRejectedReason}
	sessionRouteContext     = &UpstreamFailoverError{StatusCode: http.StatusBadRequest, Reason: OpenAIContextExceededReason}
)

func TestRelayIsolationPinnedReplacementDoesNotRebindNextTurn(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
		h.request(nil)
		ctx := h.route(sessionRouteTestSession, sessionRouteTestModel)
		tried := h.serve(ctx, sessionRouteTestSession, sessionRouteTestModel, map[int64]*UpstreamFailoverError{1: {StatusCode: 400, Reason: OpenAIRelayUnknown400Reason}})
		require.Equal(h.t, []int64{1, 2}, tried)
		h.confirm(ctx, &h.accounts[1])
		other := WithOpenAIModelStickySession(ctx, PlatformOpenAI, sessionRouteTestSession, sessionRouteOtherModel)
		h.confirm(other, &h.accounts[1])
		require.Zero(h.t, h.binding(sessionRouteOtherModel))
		require.Equal(h.t, int64(1), h.binding(sessionRouteTestModel))
		require.Zero(h.t, h.hold(sessionRouteTestModel))
	})
}

func TestRelayIsolationPreservesSharedRoute(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2, 3}, func(h *sessionRouteHarness) {
		require.Equal(h.t, []int64{1}, h.request(nil))
		for i := 0; i < 3; i++ {
			tried := h.request(map[int64]*UpstreamFailoverError{
				1: {StatusCode: 400, Reason: OpenAIRelayUnknown400Reason},
				2: {StatusCode: 503, Reason: OpenAIRouteCircuitOpenReason},
			})
			require.Equal(h.t, []int64{1, 2, 3}, tried)
			require.Equal(h.t, int64(1), h.binding(sessionRouteTestModel))
			require.Zero(h.t, h.hold(sessionRouteTestModel))
			require.Equal(h.t, []int64{1}, h.request(nil))
		}
	})
}

func TestOpenAISessionRoute_ModelsKeepSeparateBindings(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2, 3}, func(h *sessionRouteHarness) {
		delete(h.accounts[0].Credentials["model_mapping"].(map[string]any), sessionRouteOtherModel)
		require.Equal(h.t, []int64{1}, h.request(nil))
		other := h.route(sessionRouteTestSession, sessionRouteOtherModel)
		require.Equal(h.t, []int64{2}, h.serve(other, sessionRouteTestSession, sessionRouteOtherModel, nil))
		h.accounts[0].Priority = 9
		require.Equal(h.t, []int64{1}, h.request(nil))
		require.Equal(h.t, int64(1), h.binding(sessionRouteTestModel))
		require.Equal(h.t, int64(2), h.binding(sessionRouteOtherModel))
	})
}

func TestOpenAISessionRoute_NewModelPrefersSessionAccount(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
		other := func() []int64 {
			return h.serve(h.route(sessionRouteTestSession, sessionRouteOtherModel), sessionRouteTestSession, sessionRouteOtherModel, nil)
		}
		require.Equal(h.t, []int64{1, 2}, h.request(map[int64]*UpstreamFailoverError{1: sessionRouteUnavailable}))
		require.Equal(h.t, []int64{2}, other())
		// The inherited account was temporary, so the new model moves back too.
		h.now = h.now.Add(openAISessionHoldSteps[0])
		require.Equal(h.t, []int64{1}, other())
	})
}

func TestOpenAISessionRoute_SwitchIsRemembered(t *testing.T) {
	for name, failure := range map[string]*UpstreamFailoverError{"history": sessionRouteHistory, "context": sessionRouteContext} {
		t.Run(name, func(t *testing.T) {
			forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
				require.Equal(h.t, []int64{1}, h.request(nil))
				require.Equal(h.t, []int64{1, 2}, h.request(map[int64]*UpstreamFailoverError{1: failure}))
				require.Equal(h.t, []int64{2}, h.request(nil))
				require.Equal(h.t, []int64{1}, h.serve(h.route("other", sessionRouteTestModel), "other", sessionRouteTestModel, nil))

				// The hold ends first, but the refusal still cools the account.
				h.now = h.now.Add(openAISessionHoldSteps[0])
				require.Equal(h.t, []int64{2}, h.request(nil))
				h.now = h.now.Add(openAISessionCooldownDuration - openAISessionHoldSteps[0])
				require.Equal(h.t, []int64{1}, h.request(nil))
			})
		})
	}
}

func TestOpenAISessionRoute_CooledAccountIsTriedLast(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2, 3}, func(h *sessionRouteHarness) {
		group := sessionRouteTestGroup
		h.request(nil)
		ctx := h.route(sessionRouteTestSession, sessionRouteTestModel)
		h.svc.NoteOpenAISessionFailover(ctx, &group, &h.accounts[0], sessionRouteHistory)

		require.Equal(h.t, []int64{2, 3, 1}, h.request(map[int64]*UpstreamFailoverError{2: sessionRouteUnavailable, 3: sessionRouteUnavailable}))
		// Serving the session proves the refusal is over.
		require.Equal(h.t, []int64{1}, h.request(nil))
	})
}

func TestOpenAISessionRoute_CooledAccountComesAfterBusyOnes(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
		group := sessionRouteTestGroup
		ctx := h.route(sessionRouteTestSession, sessionRouteTestModel)
		h.svc.NoteOpenAISessionFailover(ctx, &group, &h.accounts[0], sessionRouteHistory)
		h.full[2] = false
		require.Equal(h.t, int64(2), h.selectOn(h.route(sessionRouteTestSession, sessionRouteTestModel), "", sessionRouteTestSession, sessionRouteTestModel, nil).ID)
		// The path without wait plans orders candidates the same way.
		account, err := h.svc.SelectAccountForModelWithExclusions(h.route(sessionRouteTestSession, sessionRouteTestModel), &group, sessionRouteTestSession, sessionRouteTestModel, nil)
		require.NoError(h.t, err)
		require.Equal(h.t, int64(2), account.ID)
	})
}

func TestOpenAISessionRoute_TemporaryBindingMovesBackInSteps(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
		down := map[int64]*UpstreamFailoverError{1: sessionRouteUnavailable}
		require.Equal(h.t, []int64{1}, h.request(nil))
		require.Equal(h.t, []int64{1, 2}, h.request(down))
		for _, step := range []int{1, 2, 3, 3} {
			h.requireHold(step)
			hold := h.hold(sessionRouteTestModel)
			h.now = h.now.Add(openAISessionHoldSteps[step-1] - time.Second)
			require.Equal(h.t, []int64{2}, h.request(nil))
			require.Equal(h.t, hold, h.hold(sessionRouteTestModel), "an ordinary success changes neither time nor step")
			h.now = h.now.Add(time.Second)
			require.Equal(h.t, []int64{1, 2}, h.request(down))
		}

		h.now = h.now.Add(openAISessionHoldSteps[2])
		require.Equal(h.t, []int64{1}, h.request(nil))
		require.Zero(h.t, h.hold(sessionRouteTestModel))
		require.Equal(h.t, []int64{1}, h.request(nil))
		require.Equal(h.t, []int64{1, 2}, h.request(down))
		h.requireHold(1)
	})
}

func TestOpenAISessionRoute_ConcurrentFailuresAdvanceHoldOnce(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
		group := sessionRouteTestGroup
		// start selects account 1 and fails; finish succeeds on account 2.
		start := func() context.Context {
			ctx := h.route(sessionRouteTestSession, sessionRouteTestModel)
			account := h.selectOn(ctx, "", sessionRouteTestSession, sessionRouteTestModel, nil)
			require.Equal(h.t, int64(1), account.ID)
			h.svc.NoteOpenAISessionFailover(ctx, &group, account, sessionRouteUnavailable)
			return ctx
		}
		finish := func(ctx context.Context) {
			account := h.selectOn(ctx, "", sessionRouteTestSession, sessionRouteTestModel, map[int64]struct{}{1: {}})
			require.Equal(h.t, int64(2), account.ID)
			h.confirm(ctx, account)
		}
		h.request(nil)
		for _, step := range []int{1, 2, 3} {
			first, second := start(), start()
			finish(first)
			h.requireHold(step)
			hold := h.hold(sessionRouteTestModel)
			h.now = h.now.Add(time.Second)
			finish(second)
			require.Equal(h.t, hold, h.hold(sessionRouteTestModel))
			h.now = h.now.Add(openAISessionHoldSteps[step-1])
		}
	})
}

func TestOpenAISessionRoute_UndecodableHoldIsIgnored(t *testing.T) {
	now := time.Now().Unix()
	for _, value := range []int64{0, -1, 1, now, now * 10, now*10 + 4} {
		require.Zero(t, decodeOpenAISessionHold(value), value)
	}
	forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
		down := map[int64]*UpstreamFailoverError{1: sessionRouteUnavailable}
		h.request(down)
		h.cache.sessionBindings[openAISessionRouteFromContext(h.route(sessionRouteTestSession, sessionRouteTestModel)).holdKey()] = 7
		h.now = h.now.Add(time.Hour)
		require.Equal(h.t, []int64{2}, h.request(nil))
		require.Equal(h.t, []int64{2, 1}, h.request(map[int64]*UpstreamFailoverError{2: sessionRouteUnavailable}))
		require.Equal(h.t, []int64{1, 2}, h.request(down))
		h.requireHold(1)
	})
}

func TestOpenAISessionRoute_FailedReturnGoesBackToStickyAccount(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 1, 3}, func(h *sessionRouteHarness) {
		require.Equal(h.t, int64(3), h.request(map[int64]*UpstreamFailoverError{1: sessionRouteUnavailable, 2: sessionRouteUnavailable})[2])
		h.now = h.now.Add(openAISessionHoldSteps[0])
		// One failed attempt to move back is enough for one request.
		tried := h.request(map[int64]*UpstreamFailoverError{1: sessionRouteUnavailable, 2: sessionRouteUnavailable})
		require.Len(h.t, tried, 2)
		require.Equal(h.t, int64(3), tried[1])
	})
}

func TestOpenAISessionRoute_ReturnNeedsASelectableAccount(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2, 2}, func(h *sessionRouteHarness) {
		h.request(map[int64]*UpstreamFailoverError{1: sessionRouteUnavailable})
		bound := h.binding(sessionRouteTestModel)
		require.NotEqual(h.t, int64(1), bound)
		hold := h.hold(sessionRouteTestModel)
		h.now = h.now.Add(openAISessionHoldSteps[0])

		h.full[1] = false
		require.Equal(h.t, []int64{bound}, h.request(nil), "no slot")
		delete(h.full, 1)
		h.loads[1] = &AccountLoadInfo{AccountID: 1, LoadRate: 100, CurrentConcurrency: 1}
		h.full[1] = false
		require.Equal(h.t, []int64{bound}, h.request(nil), "full")
		delete(h.loads, 1)
		delete(h.full, 1)
		until := time.Now().Add(time.Hour)
		h.accounts[0].RateLimitResetAt = &until
		require.Equal(h.t, []int64{bound}, h.request(nil), "rate limited")
		require.Equal(h.t, hold, h.hold(sessionRouteTestModel), "nothing was attempted")
		h.accounts[0].RateLimitResetAt = nil
		require.Equal(h.t, []int64{1}, h.request(nil))
	})
}

func TestOpenAISessionRoute_PermanentBindingStays(t *testing.T) {
	t.Run("same priority", func(t *testing.T) {
		forEachSessionRouteScheduler(t, []int{1, 1}, func(h *sessionRouteHarness) {
			first := h.request(nil)[0]
			other := h.request(map[int64]*UpstreamFailoverError{first: sessionRouteUnavailable})[1]
			require.NotEqual(h.t, first, other)
			require.Zero(h.t, h.hold(sessionRouteTestModel))
			h.now = h.now.Add(time.Hour)
			require.Equal(h.t, []int64{other}, h.request(nil))
		})
	})
	t.Run("binding from before the hold existed", func(t *testing.T) {
		forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
			h.cache.sessionBindings = map[string]int64{"openai:" + sessionRouteTestSession: 2}
			require.Equal(h.t, []int64{2}, h.request(nil))
			h.now = h.now.Add(time.Hour)
			require.Equal(h.t, []int64{2}, h.request(nil))
		})
	})
}

func TestOpenAISessionRoute_PinnedRequestNeverMovesBack(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
		down := map[int64]*UpstreamFailoverError{1: sessionRouteUnavailable, 2: nil}
		h.request(down)
		h.now = h.now.Add(openAISessionHoldSteps[0])

		pinned := func() context.Context {
			return WithOpenAISessionRoutePinned(h.route(sessionRouteTestSession, sessionRouteTestModel))
		}
		require.Equal(h.t, []int64{2}, h.serve(pinned(), sessionRouteTestSession, sessionRouteTestModel, nil))
		ctx := h.route(sessionRouteTestSession, sessionRouteTestModel)
		require.Equal(h.t, int64(2), h.selectOn(ctx, "resp_unknown", sessionRouteTestSession, sessionRouteTestModel, nil).ID)
		// It still switches when its account fails.
		require.Equal(h.t, []int64{2, 1}, h.serve(pinned(), sessionRouteTestSession, sessionRouteTestModel, map[int64]*UpstreamFailoverError{2: sessionRouteUnavailable}))
	})
}

func TestOpenAISessionRoute_DisabledAccountMovesSession(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2, 3}, func(h *sessionRouteHarness) {
		h.request(nil)
		h.accounts[0].Schedulable = false
		ctx := h.route(sessionRouteTestSession, sessionRouteTestModel)
		account := h.selectOn(ctx, "", sessionRouteTestSession, sessionRouteTestModel, nil)
		require.Equal(h.t, int64(2), account.ID)
		require.Zero(h.t, h.binding(sessionRouteTestModel), "selection drops the binding of a disabled account")
		h.confirm(ctx, account)
		require.Equal(h.t, int64(2), h.binding(sessionRouteTestModel))
		require.Zero(h.t, h.hold(sessionRouteTestModel), "a disabled account is not a temporary condition")

		h.accounts[1].Priority, h.accounts[2].Priority = 3, 2
		require.Equal(h.t, []int64{2}, h.request(nil))
	})
}

func TestOpenAISessionRoute_RateLimitedBetterAccountMakesBindingTemporary(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
		until := time.Now().Add(time.Hour)
		h.accounts[0].RateLimitResetAt = &until
		require.Equal(h.t, []int64{2}, h.request(nil))
		require.NotZero(h.t, h.hold(sessionRouteTestModel))
		h.accounts[0].RateLimitResetAt = nil
		require.Equal(h.t, []int64{2}, h.request(nil))
		h.now = h.now.Add(openAISessionHoldSteps[0])
		require.Equal(h.t, []int64{1}, h.request(nil))
	})
}

func TestOpenAISessionRoute_SnapshotHiddenAccountMakesBindingTemporary(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
		until := time.Now().Add(time.Hour)
		h.accounts[0].RateLimitResetAt = &until
		h.svc.schedulerSnapshot = &SchedulerSnapshotService{cache: &openAISnapshotCacheStub{
			snapshotAccounts: []*Account{&h.accounts[0], &h.accounts[1]},
			accountsByID:     map[int64]*Account{1: &h.accounts[0], 2: &h.accounts[1]},
		}}
		require.Equal(h.t, []int64{2}, h.request(nil))
		require.NotZero(h.t, h.hold(sessionRouteTestModel))
	})
}

func TestOpenAISessionRoute_ConcurrentRebindSurvives(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2, 3}, func(h *sessionRouteHarness) {
		group := sessionRouteTestGroup
		h.request(nil)
		slow := h.route(sessionRouteTestSession, sessionRouteTestModel)
		require.Equal(h.t, int64(1), h.selectOn(slow, "", sessionRouteTestSession, sessionRouteTestModel, nil).ID)

		require.Equal(h.t, []int64{1, 2}, h.request(map[int64]*UpstreamFailoverError{1: sessionRouteUnavailable}))
		hold := h.hold(sessionRouteTestModel)
		h.now = h.now.Add(time.Minute)

		h.confirm(slow, &h.accounts[0])
		h.svc.NoteOpenAISessionFailover(slow, &group, &h.accounts[0], sessionRouteUnavailable)
		h.confirm(slow, &h.accounts[2])
		require.Equal(h.t, int64(2), h.binding(sessionRouteTestModel))
		require.Equal(h.t, hold, h.hold(sessionRouteTestModel))
	})
}

func TestOpenAISessionRoute_SpilloverKeepsBinding(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
		h.request(nil)
		ctx := h.route(sessionRouteTestSession, sessionRouteTestModel)
		h.selectOn(ctx, "", sessionRouteTestSession, sessionRouteTestModel, nil)
		markOpenAISessionSpillover(ctx)
		h.confirm(ctx, &h.accounts[1])
		require.Equal(h.t, int64(1), h.binding(sessionRouteTestModel))
		require.Equal(h.t, []int64{1}, h.request(nil))
	})
}

func TestOpenAISessionRoute_RedisCost(t *testing.T) {
	forEachSessionRouteScheduler(t, []int{1, 2}, func(h *sessionRouteHarness) {
		require.Equal(h.t, []int64{1}, h.serve(context.Background(), "", sessionRouteTestModel, nil))
		require.Zero(h.t, h.cache.gets, "requests without a session must not read bindings")
		h.request(nil)
		h.cache.gets = 0
		h.request(nil)
		require.LessOrEqual(h.t, h.cache.gets, 2, "a sticky hit reads its binding and its hold")
		require.Len(h.t, h.cache.sessionBindings, 2)

		h.cache.err = errors.New("redis unavailable")
		ctx := h.route(sessionRouteTestSession, sessionRouteTestModel)
		require.Equal(h.t, int64(1), h.selectOn(ctx, "", sessionRouteTestSession, sessionRouteTestModel, nil).ID)
	})
}

func TestConfirmOpenAISessionRoute_IgnoresUnfinishedRequests(t *testing.T) {
	cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:session": 10}}
	svc := &OpenAIGatewayService{cache: cache}
	ctx := WithOpenAIModelStickySession(context.Background(), PlatformOpenAI, "session", "model")
	id, err := svc.getStickySessionAccountID(ctx, nil, "session")
	require.NoError(t, err)
	require.Equal(t, int64(10), id)

	account := &Account{ID: 20}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.NoError(t, svc.ConfirmOpenAISessionRoute(ctx, nil, account, nil, nil))
	require.NoError(t, svc.ConfirmOpenAISessionRoute(ctx, nil, account, &OpenAIForwardResult{}, context.Canceled))
	require.NoError(t, svc.ConfirmOpenAISessionRoute(ctx, nil, account, &OpenAIForwardResult{ClientDisconnect: true}, nil))
	require.NoError(t, svc.ConfirmOpenAISessionRoute(ctx, nil, account, &OpenAIForwardResult{UpstreamTerminalEvent: "response.failed"}, nil))
	require.NoError(t, svc.ConfirmOpenAISessionRoute(canceled, nil, account, &OpenAIForwardResult{}, nil))
	require.NoError(t, svc.ConfirmOpenAISessionRoute(context.Background(), nil, account, &OpenAIForwardResult{}, nil))
	require.Equal(t, map[string]int64{"openai:session": 10}, cache.sessionBindings)

	require.NoError(t, svc.ConfirmOpenAISessionRoute(ctx, nil, account, &OpenAIForwardResult{UpstreamTerminalEvent: "response.done"}, nil))
	require.Equal(t, int64(20), cache.sessionBindings["openai:session"])
	require.Len(t, cache.sessionBindings, 2)
}

func TestConfirmOpenAISessionRoute_WebSocketTurnsReuseTheRoute(t *testing.T) {
	cache := &sessionRouteTestCache{}
	svc := &OpenAIGatewayService{cache: cache}
	high, low := &Account{ID: 1, Priority: 1}, &Account{ID: 2, Priority: 2}
	ctx := WithOpenAIModelStickySession(context.Background(), PlatformOpenAI, "session", "model")
	require.Equal(t, ctx, WithOpenAIModelStickySession(ctx, PlatformOpenAI, "session", "model"))
	svc.NoteOpenAISessionFailover(ctx, nil, high, sessionRouteUnavailable)
	start := time.Now()
	openAISessionRouteNow = func() time.Time { return start }
	t.Cleanup(func() { openAISessionRouteNow = time.Now })
	holdKey := openAISessionRouteFromContext(ctx).holdKey()
	require.NoError(t, svc.ConfirmOpenAISessionRoute(ctx, nil, low, &OpenAIForwardResult{}, nil))
	hold := cache.sessionBindings[holdKey]
	require.NotZero(t, hold)
	start = start.Add(time.Minute)
	require.NoError(t, svc.ConfirmOpenAISessionRoute(ctx, nil, low, &OpenAIForwardResult{}, nil))
	require.Equal(t, hold, cache.sessionBindings[holdKey])

	// A turn on another model was never selected for: it inherits the hold but
	// must not replace what that model is bound to.
	other := WithOpenAIModelStickySession(ctx, PlatformOpenAI, "session", "other")
	require.NoError(t, svc.ConfirmOpenAISessionRoute(other, nil, low, &OpenAIForwardResult{}, nil))
	otherRoute := openAISessionRouteFromContext(other)
	require.Equal(t, hold, cache.sessionBindings[otherRoute.holdKey()])
	cache.sessionBindings[otherRoute.bindingKey()] = 3
	other = WithOpenAIModelStickySession(ctx, PlatformOpenAI, "session", "other")
	require.NoError(t, svc.ConfirmOpenAISessionRoute(other, nil, low, &OpenAIForwardResult{}, nil))
	require.Equal(t, int64(3), cache.sessionBindings[otherRoute.bindingKey()])
}

func TestOpenAISessionRoute_GuardianFindsParentAccount(t *testing.T) {
	const parent = "thread-parent"
	currentHash, legacyHash := deriveOpenAISessionHashes(parent)
	svc := &OpenAIGatewayService{cache: &schedulerTestGatewayCache{}}
	ctx := withOpenAILegacySessionHash(WithOpenAIModelStickySession(context.Background(), PlatformOpenAI, currentHash, "model"), legacyHash)
	require.NoError(t, svc.ConfirmOpenAISessionRoute(ctx, nil, &Account{ID: 38}, &OpenAIForwardResult{}, nil))

	guardian := guardianAffinityTestContext(t, codexAutoReviewModel, "guardian", parent, "")
	child := WithOpenAIModelStickySession(guardian, PlatformOpenAI, "child", codexAutoReviewModel)
	require.Equal(t, int64(38), svc.resolveOpenAIGuardianParentAccountID(child, nil))
	require.Equal(t, guardian, WithOpenAIModelStickySession(guardian, PlatformOpenAI, currentHash, codexAutoReviewModel))
}

func TestOpenAISessionRouteStore_IsBounded(t *testing.T) {
	now := time.Now()
	openAISessionRouteNow = func() time.Time { return now }
	t.Cleanup(func() { openAISessionRouteNow = time.Now })
	var store openAISessionRouteStore
	key := func(i int) openAISessionCooldownKey { return openAISessionCooldownKey{group: int64(i), session: "s"} }
	for i := range openAISessionCooldownMaxSessions + 5 {
		store.cool(key(i), 1)
	}
	require.Len(t, store.sessions, openAISessionCooldownMaxSessions)
	require.False(t, store.cooled(key(0), 1))
	require.True(t, store.cooled(key(openAISessionCooldownMaxSessions), 1))
	now = now.Add(openAISessionCooldownDuration)
	store.cool(key(-1), 1)
	require.Len(t, store.sessions, 1)

	require.True(t, store.shouldLogSkip("1:rate_limited"))
	require.False(t, store.shouldLogSkip("1:rate_limited"))
	now = now.Add(openAISkippedPriorityLogInterval)
	require.True(t, store.shouldLogSkip("1:rate_limited"))
}
