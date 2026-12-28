//go:build unit

package service

import (
	"context"
	"errors"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func goPoolAccount(id int64, used float64, now time.Time) Account {
	window := OpenCodeGoUsageWindow{Percent: used, ResetsAt: now.Add(72 * time.Hour)}
	extra := OpenCodeGoSchedulingExtra(&OpenCodeGoUsageSnapshot{Status: OpenCodeGoUsageStatusOK, FetchedAt: &now, Data: &OpenCodeGoUsageData{Rolling: window, Weekly: window, Monthly: window}})
	return Account{ID: id, Type: AccountTypeAPIKey, Platform: PlatformOpenCodeGo, Status: StatusActive, Schedulable: true, GroupIDs: []int64{7}, Concurrency: 1, Extra: extra}
}

func TestOpenCodeGoHeadroom(t *testing.T) {
	now := time.Date(2026, 12, 13, 23, 59, 0, 0, time.UTC)
	account := goPoolAccount(1, 20, now)
	check := func(want float64, known bool) {
		got, ok := openCodeGoHeadroom(&account, now)
		require.Equal(t, known, ok)
		require.InDelta(t, want, got, 1e-9)
	}
	check(.8, true)
	delete(account.Extra, "opencode_go_weekly_used_percent")
	check(.695, true)
	account.Extra["opencode_go_5h_reset_at"] = now.Format(time.RFC3339)
	check(.65, true)
	for _, invalid := range []any{math.NaN(), math.Inf(1), -1, 101, "bad"} {
		account.Extra["opencode_go_monthly_used_percent"] = invalid
		check(.5, false)
	}
	account = goPoolAccount(1, 100, now)
	check(.05, true)
	for _, age := range []time.Duration{-time.Second, 31 * time.Minute} {
		account.Extra["opencode_go_usage_updated_at"] = now.Add(-age).Format(time.RFC3339)
		check(.5, false)
	}
	account.Extra = nil
	check(.5, false)
}

func TestOpenCodeGoPoolDistribution(t *testing.T) {
	now := time.Now().UTC()
	first, second := goPoolAccount(1, 20, now), goPoolAccount(2, 80, now)
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenCodeGo}
	pool := []openAIAccountCandidateScore{{account: &first}, {account: &second}}
	count := 0
	for index := range 10000 {
		req.SessionHash = "session-" + strconv.Itoa(index)
		seed := deriveOpenAISelectionSeed(req)
		order, ok := orderOpenCodeGoPool(pool, req, now, seed)
		require.True(t, ok)
		require.Len(t, order, 2)
		require.NotEqual(t, order[0].account.ID, order[1].account.ID)
		if order[0].account.ID == 1 {
			count++
		}
		if index < 100 {
			reversed, _ := orderOpenCodeGoPool([]openAIAccountCandidateScore{pool[1], pool[0]}, req, now, seed)
			require.Equal(t, order, reversed)
		}
	}
	t.Logf("high headroom first: %d/10000", count)
	require.GreaterOrEqual(t, count, 7700)
	require.LessOrEqual(t, count, 8300)
	require.EqualValues(t, 1, pool[0].account.ID)
	for _, layer := range []string{"priority", "health", "load"} {
		items := append([]openAIAccountCandidateScore(nil), pool...)
		switch layer {
		case "priority":
			first.Priority = 1
		case "health":
			first.Priority = 0
			items[0].errorRate = .99
		case "load":
			items[1].loadKnown = true
			items[1].loadInfo = &AccountLoadInfo{}
		}
		for seed := range 100 {
			order, _ := orderOpenCodeGoPool(items, req, now, uint64(seed))
			require.EqualValues(t, 2, order[0].account.ID, layer)
		}
	}
	second.Credentials = map[string]any{"account_mode": AccountModeZen}
	_, ok := orderOpenCodeGoPool(pool, req, now, 1)
	require.False(t, ok)
}

func TestOpenCodeGoPoolSelectors(t *testing.T) {
	now := time.Now().UTC()
	accounts := []Account{goPoolAccount(1, 95, now), goPoolAccount(2, 0, now)}
	group := int64(7)
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenCodeGo, GroupID: &group, RequestedModel: "deepseek-v4.1-flash"}
	pool := []openAIAccountCandidateScore{{account: &accounts[0]}, {account: &accounts[1]}}
	for index := range 100 {
		req.SessionHash = strconv.Itoa(index)
		ordered, _ := orderOpenCodeGoPool(pool, req, now, deriveOpenAISelectionSeed(req))
		if ordered[0].account.ID == 2 {
			break
		}
	}
	for _, mode := range []string{"none", "single", "batch", "failure", "top1", "top2"} {
		t.Run(mode, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Gateway.Scheduling.LoadBatchEnabled = mode != "single"
			cache := schedulerTestConcurrencyCache{}
			if mode == "failure" {
				cache.loadBatchErr = errors.New("load unavailable")
			}
			svc := &OpenAIGatewayService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}}
			if mode != "none" {
				svc.concurrencyService = NewConcurrencyService(cache)
			}
			if mode == "top1" || mode == "top2" {
				scheduler := &defaultOpenAIAccountScheduler{service: svc}
				limit := 1
				if mode == "top2" {
					limit = 2
				}
				order := scheduler.buildOpenAISelectionOrder(req, openAIAccountLoadPlan{candidates: pool, topK: limit})
				require.Len(t, order, limit)
				require.EqualValues(t, 2, order[0].account.ID)
				return
			}
			result, err := svc.selectAccountWithLoadAwareness(context.Background(), &group, req.Platform, req.SessionHash, req.RequestedModel, nil, false, "", "", false, OpenAIUpstreamTransportAny)
			require.NoError(t, err)
			require.True(t, result.Acquired)
			defer result.ReleaseFunc()
			require.EqualValues(t, 2, result.Account.ID)
		})
	}
}

func TestOpenCodeGoPoolFreshLoad(t *testing.T) {
	now := time.Now()
	group := int64(7)
	first, second := goPoolAccount(1, 20, now), goPoolAccount(2, 80, now)
	accounts := []*Account{&first, &second}
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenCodeGo, GroupID: &group, SessionHash: "fresh", RequestedModel: "deepseek-v4.1-flash"}
	initial := map[int64]*AccountLoadInfo{1: {AccountID: 1, CurrentConcurrency: 1, LoadRate: 100}, 2: {AccountID: 2, CurrentConcurrency: 1, LoadRate: 100}}
	cache := schedulerTestConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{1: initial[1], 2: {AccountID: 2}}}
	svc := &OpenAIGatewayService{accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{first, second}}, concurrencyService: NewConcurrencyService(cache)}
	scheduler := &defaultOpenAIAccountScheduler{service: svc, stats: newOpenAIAccountRuntimeStats()}
	attempt := scheduler.trySelectByLoadBalancePool(context.Background(), req, accounts, initial, newOpenAISelectionProbeBudget())
	require.NoError(t, attempt.err)
	require.NotNil(t, attempt.result)
	require.True(t, attempt.result.Acquired)
	defer attempt.result.ReleaseFunc()
	require.EqualValues(t, 2, attempt.result.Account.ID)
	pool := []openAIAccountCandidateScore{{account: &first}, {account: &second}}
	want, ok := orderOpenCodeGoPool(pool, req, now, deriveOpenAISelectionSeed(req))
	require.True(t, ok)
	plan := openAIAccountLoadPlan{candidates: pool, topK: 1, includeOverflowFallback: true, selectionTime: now}
	require.Equal(t, want, scheduler.buildOpenAISelectionOrder(req, plan))
	req.StickyWeighted = true
	req.StickyAccountID = want[1].account.ID
	plan.topK = 2
	ordered := scheduler.buildOpenAISelectionOrder(req, plan)
	require.Equal(t, req.StickyAccountID, ordered[0].account.ID)
	require.Equal(t, want[0], ordered[1])
}

func TestOpenCodeGoStickyOverflow(t *testing.T) {
	for _, mode := range []string{"single", "batch", "advanced", "weighted"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			group := int64(7)
			accounts := []Account{goPoolAccount(1, 50, time.Now()), goPoolAccount(2, 50, time.Now())}
			cfg := &config.Config{}
			cfg.Gateway.Scheduling.OpenCodeGoStickyOverflow = true
			cfg.Gateway.Scheduling.StickySessionMaxWaiting = 3
			cfg.Gateway.Scheduling.LoadBatchEnabled = mode == "batch"
			sticky := &schedulerTestGatewayCache{}
			var acquired, released []int64
			cache := schedulerTestConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{1: {AccountID: 1, CurrentConcurrency: 1, LoadRate: 100}, 2: {AccountID: 2}}, acquireResults: map[int64]bool{1: false, 2: true}, acquiredIDs: &acquired, releasedIDs: &released}
			svc := &OpenAIGatewayService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cache: sticky, concurrencyService: NewConcurrencyService(cache)}
			req := OpenAIAccountScheduleRequest{Platform: PlatformOpenCodeGo, GroupID: &group, SessionHash: "sticky", StickyAccountID: 1, StickyWeighted: mode == "weighted", RequestedModel: "deepseek-v4.1-flash", RequiredTransport: OpenAIUpstreamTransportHTTPSSE}
			require.NoError(t, svc.BindStickySession(ctx, &group, req.SessionHash, 1))
			selectNext := func() *AccountSelectionResult {
				if mode == "advanced" || mode == "weighted" {
					scheduler := &defaultOpenAIAccountScheduler{service: svc, stats: newOpenAIAccountRuntimeStats()}
					result, decision, err := scheduler.Select(ctx, req)
					require.NoError(t, err)
					require.Equal(t, result.Account.ID, decision.SelectedAccountID)
					require.Equal(t, !result.OpenCodeGoBorrowed, decision.StickySessionHit)
					return result
				}
				result, err := svc.selectAccountWithLoadAwareness(ctx, &group, req.Platform, req.SessionHash, req.RequestedModel, nil, false, "", "", false, OpenAIUpstreamTransportAny)
				require.NoError(t, err)
				return result
			}
			result := selectNext()
			require.True(t, result.OpenCodeGoBorrowed)
			require.True(t, result.Acquired)
			require.Nil(t, result.WaitPlan)
			require.EqualValues(t, 2, result.Account.ID)
			result.ReleaseFunc()
			require.Equal(t, []int64{1, 2}, acquired)
			require.Equal(t, []int64{2}, released)
			owner, err := svc.getStickySessionAccountID(ctx, &group, req.SessionHash)
			require.NoError(t, err)
			require.EqualValues(t, 1, owner)
			cache.loadMap[2].WaitingCount = 1
			result = selectNext()
			require.NotNil(t, result.WaitPlan)
			require.EqualValues(t, 1, result.WaitPlan.AccountID)
			cache.acquireResults[1] = true
			result = selectNext()
			require.True(t, result.Acquired)
			require.EqualValues(t, 1, result.Account.ID)
			result.ReleaseFunc()
			require.Equal(t, []int64{2, 1}, released)
		})
	}
}

type goPeerCache struct {
	schedulerTestConcurrencyCache
	cancel context.CancelFunc
	fail   bool
}

func (cache goPeerCache) AcquireAccountSlot(ctx context.Context, id int64, limit int, request string) (bool, error) {
	acquired, err := cache.schedulerTestConcurrencyCache.AcquireAccountSlot(ctx, id, limit, request)
	if cache.cancel != nil {
		cache.cancel()
	}
	if cache.fail {
		return false, errors.New("slot unavailable")
	}
	return acquired, err
}

func TestOpenCodeGoStickyOverflowGuards(t *testing.T) {
	for _, mode := range []string{"off", "single", "busy", "queued", "unhealthy", "blocked", "group", "model", "proxy", "excluded", "unknown", "loadError", "lostSlot", "acquireError", "shrink", "dbFailure", "parent", "previous", "preserve", "disabled", "image", "profit", "cancel", "cancelAfterSlot", "zen", "legacyGuard", "nilGroup", "emptySession"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			group := int64(7)
			req := OpenAIAccountScheduleRequest{GroupID: &group, Platform: PlatformOpenCodeGo, SessionHash: "sticky", StickyAccountID: 1, RequestedModel: "deepseek-v4.1-flash"}
			accounts := []Account{goPoolAccount(1, 50, time.Now()), goPoolAccount(2, 50, time.Now())}
			cfg := &config.Config{}
			cfg.Gateway.Scheduling.OpenCodeGoStickyOverflow = mode != "off"
			var acquired, released []int64
			load := &AccountLoadInfo{AccountID: 2}
			cache := goPeerCache{schedulerTestConcurrencyCache: schedulerTestConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{2: load}, acquiredIDs: &acquired, releasedIDs: &released, skipDefaultLoad: true}}
			stats := newOpenAIAccountRuntimeStats()
			latest := accounts
			switch mode {
			case "single":
				accounts = accounts[:1]
			case "busy":
				load.CurrentConcurrency = 1
			case "queued":
				load.WaitingCount = 1
			case "unhealthy":
				delay := 16000
				stats.report(2, true, &delay)
			case "blocked":
				accounts[1].Schedulable = false
			case "group":
				accounts[1].GroupIDs = []int64{8}
			case "model":
				accounts[1].Credentials = map[string]any{"model_mapping": map[string]any{"other": "other"}}
			case "proxy":
				accounts[1].ProxyID = &group
			case "excluded":
				req.ExcludedIDs = map[int64]struct{}{2: {}}
			case "unknown":
				delete(cache.loadMap, 2)
			case "loadError":
				cache.loadBatchErr = errors.New("load unavailable")
			case "lostSlot":
				cache.acquireResults = map[int64]bool{2: false}
			case "acquireError":
				cache.fail = true
			case "shrink":
				latest = append([]Account(nil), accounts...)
				accounts[1].Concurrency = 2
				load.CurrentConcurrency = 1
			case "dbFailure":
				latest = accounts[:1]
			case "parent":
				req.GuardianParentAccountID = 1
			case "previous":
				req.PreviousResponseID = "owner"
			case "preserve":
				req.PreserveStickyBinding = true
			case "disabled":
				req.DisableStickyEscape = true
			case "image":
				req.RequiredImageCapability = "image"
			case "profit":
				ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{groupID: group, threshold: .5})
			case "cancel":
				cancel()
			case "cancelAfterSlot":
				cache.cancel = cancel
			case "zen":
				accounts[1].Credentials = map[string]any{"account_mode": AccountModeZen}
			case "legacyGuard":
				ctx = context.WithValue(ctx, openCodeGoOverflowDisabledKey{}, true)
			case "nilGroup":
				req.GroupID = nil
			case "emptySession":
				req.SessionHash = ""
			}
			svc := &OpenAIGatewayService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: latest}, concurrencyService: NewConcurrencyService(cache)}
			result, err := svc.tryOpenCodeGoIdlePeer(ctx, req, &accounts[0], accounts, stats)
			require.Nil(t, result)
			if mode == "cancel" || mode == "cancelAfterSlot" {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				require.NoError(t, err)
			}
			if mode == "lostSlot" || mode == "acquireError" || mode == "cancelAfterSlot" {
				require.Equal(t, []int64{2}, acquired)
			} else {
				require.Empty(t, acquired)
			}
			if mode == "cancelAfterSlot" {
				require.Equal(t, []int64{2}, released)
			} else {
				require.Empty(t, released)
			}
		})
	}
}

func TestOpenCodeGoStickyOverflowSnapshotHydrationAndRecheck(t *testing.T) {
	ctx := context.Background()
	group := int64(7)
	now := time.Now().UTC()

	t.Run("hydrates sticky wait plan when snapshot strips proxy metadata", func(t *testing.T) {
		proxyID := int64(51)
		proxy := &Proxy{ID: proxyID, Protocol: "http", Host: "sticky-proxy.test", Port: 8080}
		fullA := goPoolAccount(1, 20, now)
		fullA.ProxyID = &proxyID
		fullA.Proxy = proxy
		fullB := goPoolAccount(2, 20, now)
		fullB.ProxyID = &proxyID
		fullB.Proxy = proxy

		// Simulate Redis scheduler snapshot metadata objects that intentionally omit ProxyID/Proxy.
		snapA := fullA
		snapA.ProxyID, snapA.Proxy = nil, nil
		snapB := fullB
		snapB.ProxyID, snapB.Proxy = nil, nil

		cfg := &config.Config{}
		cfg.Gateway.Scheduling.OpenCodeGoStickyOverflow = true
		cfg.Gateway.Scheduling.StickySessionMaxWaiting = 3

		sticky := &schedulerTestGatewayCache{}
		cache := schedulerTestConcurrencyCache{
			// Snapshot load claims A has room so tryFullSticky skips; actual acquire races and loses.
			// B has a waiting request so no idle peer can be borrowed.
			loadMap: map[int64]*AccountLoadInfo{
				1: {AccountID: 1, CurrentConcurrency: 0, LoadRate: 0},
				2: {AccountID: 2, CurrentConcurrency: 0, WaitingCount: 1, LoadRate: 0},
			},
			acquireResults: map[int64]bool{1: false, 2: false},
		}
		snapshotSvc := &SchedulerSnapshotService{
			cache: &openAISnapshotCacheStub{
				snapshotAccounts: []*Account{&snapA, &snapB},
				accountsByID:     map[int64]*Account{1: &fullA, 2: &fullB},
			},
			accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{fullA, fullB}},
		}
		svc := &OpenAIGatewayService{
			cfg:                cfg,
			accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{fullA, fullB}},
			cache:              sticky,
			concurrencyService: NewConcurrencyService(cache),
			schedulerSnapshot:  snapshotSvc,
		}
		req := OpenAIAccountScheduleRequest{
			Platform:          PlatformOpenCodeGo,
			GroupID:           &group,
			SessionHash:       "sticky-hydrate",
			StickyAccountID:   1,
			StickyWeighted:    true,
			RequestedModel:    "deepseek-v4.1-flash",
			RequiredTransport: OpenAIUpstreamTransportHTTPSSE,
		}
		require.NoError(t, svc.BindStickySession(ctx, &group, req.SessionHash, 1))

		scheduler := &defaultOpenAIAccountScheduler{service: svc, stats: newOpenAIAccountRuntimeStats()}
		result, decision, err := scheduler.Select(ctx, req)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.NotNil(t, result.WaitPlan)
		require.EqualValues(t, 1, result.WaitPlan.AccountID)
		require.EqualValues(t, 1, decision.SelectedAccountID)
		require.NotNil(t, result.Account.ProxyID, "wait plan account must retain bound ProxyID")
		require.EqualValues(t, proxyID, *result.Account.ProxyID)
		require.NotNil(t, result.Account.Proxy, "wait plan account must retain hydrated Proxy")
		require.Equal(t, proxy.Host, result.Account.Proxy.Host)
	})

	t.Run("stale sticky disabled in DB clears binding and selects healthy peer normally", func(t *testing.T) {
		proxyID := int64(52)
		proxy := &Proxy{ID: proxyID, Protocol: "http", Host: "peer-proxy.test", Port: 8080}
		snapA := goPoolAccount(1, 20, now)
		snapB := goPoolAccount(2, 20, now)

		dbA := snapA
		dbA.Status = StatusDisabled
		dbA.Schedulable = false
		dbB := snapB
		dbB.ProxyID = &proxyID
		dbB.Proxy = proxy

		cfg := &config.Config{}
		cfg.Gateway.Scheduling.OpenCodeGoStickyOverflow = true
		cfg.Gateway.Scheduling.StickySessionMaxWaiting = 3

		sticky := &schedulerTestGatewayCache{}
		var acquired, released []int64
		cache := schedulerTestConcurrencyCache{
			loadMap: map[int64]*AccountLoadInfo{
				1: {AccountID: 1, CurrentConcurrency: 0, LoadRate: 0},
				2: {AccountID: 2, CurrentConcurrency: 0, LoadRate: 0},
			},
			acquireResults: map[int64]bool{1: false, 2: true},
			acquiredIDs:    &acquired,
			releasedIDs:    &released,
		}
		snapshotSvc := &SchedulerSnapshotService{
			cache: &openAISnapshotCacheStub{
				snapshotAccounts: []*Account{&snapA, &snapB},
				accountsByID:     map[int64]*Account{1: &dbA, 2: &dbB},
			},
			accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{dbA, dbB}},
		}
		svc := &OpenAIGatewayService{
			cfg:                cfg,
			accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{dbA, dbB}},
			cache:              sticky,
			concurrencyService: NewConcurrencyService(cache),
			schedulerSnapshot:  snapshotSvc,
		}
		req := OpenAIAccountScheduleRequest{
			Platform:          PlatformOpenCodeGo,
			GroupID:           &group,
			SessionHash:       "sticky-stale-disabled",
			StickyAccountID:   1,
			StickyWeighted:    true,
			RequestedModel:    "deepseek-v4.1-flash",
			RequiredTransport: OpenAIUpstreamTransportHTTPSSE,
		}
		require.NoError(t, svc.BindStickySession(ctx, &group, req.SessionHash, 1))

		scheduler := &defaultOpenAIAccountScheduler{service: svc, stats: newOpenAIAccountRuntimeStats()}
		result, _, err := scheduler.Select(ctx, req)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.True(t, result.Acquired)
		require.False(t, result.OpenCodeGoBorrowed, "disabled sticky account must be replaced normally, not borrowed")
		require.EqualValues(t, 2, result.Account.ID)
		require.NotNil(t, result.Account.ProxyID)
		result.ReleaseFunc()

		owner, err := svc.getStickySessionAccountID(ctx, &group, req.SessionHash)
		require.NoError(t, err)
		require.EqualValues(t, 2, owner, "sticky session must rebind to healthy peer after stale sticky fails DB recheck")
	})
}

func TestOpenCodeGoStickyOverflowHotToggleViaSettingService(t *testing.T) {
	for _, mode := range []string{"single", "batch", "advanced"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			group := int64(7)
			accounts := []Account{goPoolAccount(1, 50, time.Now()), goPoolAccount(2, 50, time.Now())}
			cfg := &config.Config{}
			cfg.Gateway.Scheduling.OpenCodeGoStickyOverflow = false
			cfg.Gateway.Scheduling.StickySessionMaxWaiting = 3
			cfg.Gateway.Scheduling.LoadBatchEnabled = mode == "batch"

			settingRepo := &upstreamBillingProbeSettingRepo{}
			settingSvc := NewSettingService(settingRepo, cfg)
			sticky := &schedulerTestGatewayCache{}
			var acquired, released []int64
			cache := schedulerTestConcurrencyCache{
				loadMap:        map[int64]*AccountLoadInfo{1: {AccountID: 1, CurrentConcurrency: 1, LoadRate: 100}, 2: {AccountID: 2}},
				acquireResults: map[int64]bool{1: false, 2: true},
				acquiredIDs:    &acquired,
				releasedIDs:    &released,
			}
			svc := &OpenAIGatewayService{
				cfg:                cfg,
				accountRepo:        schedulerTestOpenAIAccountRepo{accounts: accounts},
				cache:              sticky,
				concurrencyService: NewConcurrencyService(cache),
				settingService:     settingSvc,
			}
			req := OpenAIAccountScheduleRequest{
				Platform:          PlatformOpenCodeGo,
				GroupID:           &group,
				SessionHash:       "sticky-hot-toggle",
				StickyAccountID:   1,
				RequestedModel:    "deepseek-v4.1-flash",
				RequiredTransport: OpenAIUpstreamTransportHTTPSSE,
			}
			require.NoError(t, svc.BindStickySession(ctx, &group, req.SessionHash, 1))

			selectNext := func() *AccountSelectionResult {
				if mode == "advanced" {
					scheduler := &defaultOpenAIAccountScheduler{service: svc, stats: newOpenAIAccountRuntimeStats()}
					result, _, err := scheduler.Select(ctx, req)
					require.NoError(t, err)
					return result
				}
				result, err := svc.selectAccountWithLoadAwareness(ctx, &group, req.Platform, req.SessionHash, req.RequestedModel, nil, false, "", "", false, OpenAIUpstreamTransportAny)
				require.NoError(t, err)
				return result
			}

			// Default off: must not use OpenCode Go borrow path.
			result := selectNext()
			require.False(t, result.OpenCodeGoBorrowed)
			if mode == "advanced" {
				// Advanced mode falls through to sticky escape (re-bind) rather than borrowing.
				if result.ReleaseFunc != nil {
					result.ReleaseFunc()
				}
				require.NoError(t, svc.BindStickySession(ctx, &group, req.SessionHash, 1))
			} else {
				require.NotNil(t, result.WaitPlan)
				require.EqualValues(t, 1, result.WaitPlan.AccountID)
			}

			// Hot-enable via SettingService without touching static config.
			require.NoError(t, settingSvc.SetOpenCodeGoUsageSettings(ctx, &OpenCodeGoUsageSettings{
				Enabled:         false,
				IntervalMinutes: 15,
				DebounceMinutes: 1,
				StickyOverflow:  true,
			}))
			result = selectNext()
			require.True(t, result.OpenCodeGoBorrowed)
			require.True(t, result.Acquired)
			require.EqualValues(t, 2, result.Account.ID)
			result.ReleaseFunc()
			owner, err := svc.getStickySessionAccountID(ctx, &group, req.SessionHash)
			require.NoError(t, err)
			require.EqualValues(t, 1, owner, "borrowing must preserve sticky owner")

			// Hot-disable immediately stops borrowing.
			require.NoError(t, settingSvc.SetOpenCodeGoUsageSettings(ctx, &OpenCodeGoUsageSettings{
				Enabled:         false,
				IntervalMinutes: 15,
				DebounceMinutes: 1,
				StickyOverflow:  false,
			}))
			result = selectNext()
			require.False(t, result.OpenCodeGoBorrowed)
			if mode == "advanced" {
				if result.ReleaseFunc != nil {
					result.ReleaseFunc()
				}
			} else {
				require.NotNil(t, result.WaitPlan)
				require.EqualValues(t, 1, result.WaitPlan.AccountID)
			}
		})
	}
}
