//go:build candysim

package candy

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type usdFixture struct {
	calls   atomic.Int32
	charge  int64
	missing bool
}

func (r *usdFixture) Resolve(_ context.Context, _ int64, _ ProbeSettings, _ bool) ProbeRoute {
	return ProbeRoute{Mapped: "model", Fingerprint: "route", Quote: &ProbeQuote{
		Reserve: 50000, Version: "model-v1", Settle: func(ProbeUsage) (int64, *int64) {
			estimated := r.charge / 2
			return r.charge, &estimated
		},
	}, Send: func(_ context.Context, id string) (ProbeResult, string) {
		r.calls.Add(1)
		result := ProbeResult{Verdict: "correct", Answer: "21", ResponseID: "response-" + id}
		if !r.missing {
			result.Usage = &ProbeUsage{Model: "model", Input: 25, Output: 16, Reasoning: 12}
		}
		return result, ""
	}}
}

func TestCandyUSDAccounting(t *testing.T) {
	ctx := context.Background()
	db := testSimulator(t).db
	route := &usdFixture{charge: 20000}
	s := NewProbes(db, route)
	read := func() ProbeView {
		v, err := s.Dashboard(ctx, 1, SimFilter{})
		require.NoError(t, err)
		return v
	}
	view := read()
	require.Equal(t, "USD", view.Policy.Currency)
	policy := view.Policy.Policy
	policy.Enabled, policy.Manual, policy.Auto = true, true, true
	policy.DailyMicros = 10000001
	require.ErrorIs(t, s.SavePolicy(ctx, policy, false), ErrInvalid)
	policy.DailyMicros, policy.RoutineMicros = 200000, 120000
	require.NoError(t, s.SavePolicy(ctx, policy, false))
	var cny int64
	require.NoError(t, db.QueryRow("SELECT daily_micros FROM candy_budget").Scan(&cny))
	require.EqualValues(t, 10000000, cny)

	cfg := view.Defaults
	cfg.Group, cfg.Model = 2, "public"
	cfg.Binding = "conflicting"
	_, err := s.Preflight(ctx, 1, cfg)
	require.ErrorIs(t, err, ErrInvalid)
	cfg.Binding = ""
	cfg.Identity = "dedicated"
	unbound, err := s.Preflight(ctx, 1, cfg)
	require.NoError(t, err)
	require.Equal(t, "grant_missing", unbound.Blocked)
	require.Equal(t, "route", unbound.Route)
	require.Empty(t, unbound.Evidence)
	cfg.Identity = "account"
	pre, err := s.Preflight(ctx, 1, cfg)
	require.NoError(t, err)
	require.NotEmpty(t, pre.Evidence)
	require.Empty(t, pre.ManualBlocked)
	p, err := s.SavePlan(ctx, 1, 7, ProbeEdit{Settings: cfg, Evidence: pre.Evidence})
	require.NoError(t, err)
	queue := func(key string) int64 {
		id, err := s.Diagnose(ctx, 1, 7, Diagnostic{ID: p.ID, Revision: p.Revision, Evidence: p.Evidence, Key: key})
		require.NoError(t, err)
		return id
	}
	totals := func(settled, pending int64) {
		var got, hold, legacy int64
		require.NoError(t, db.QueryRow("SELECT usd_settled,usd_pending,settled+pending FROM candy_probe_days").Scan(&got, &hold, &legacy))
		require.Equal(t, settled, got)
		require.Equal(t, pending, hold)
		require.Zero(t, legacy)
	}
	route.missing = true
	queue("missing")
	require.NoError(t, s.tick(ctx))
	require.True(t, read().Plans[0].Calibrated)
	require.Equal(t, "conservative", read().Plans[0].Last.Cost)
	totals(50000, 0)
	route.missing = false
	id := queue("measured")
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- NewProbes(db, route).tick(ctx) }()
	}
	for range 2 {
		require.NoError(t, <-errs)
	}
	require.EqualValues(t, 2, route.calls.Load())
	totals(70000, 0)
	view = read()
	require.True(t, view.Plans[0].Calibrated)
	require.Contains(t, string(view.History), `"account_micros":10000`)
	require.NotContains(t, string(view.History), "response-")
	var ledger struct {
		Summary struct{ Count, Missing, Estimated, Charged int64 }
	}
	require.NoError(t, json.Unmarshal(view.Ledger, &ledger))
	require.EqualValues(t, 2, ledger.Summary.Count)
	require.EqualValues(t, 1, ledger.Summary.Missing)
	require.EqualValues(t, 70000, ledger.Summary.Charged)
	require.EqualValues(t, 10000, ledger.Summary.Estimated)
	_, err = db.Exec(`INSERT INTO candy_probe_receipts(issuer,subject_ref,correlation,upstream_hash,bill_ref,purpose,currency,micros,sent_day)
 SELECT issuer,subject_ref,correlation,$1,'legacy',purpose,'CNY',90000,day FROM candy_probe_attempts WHERE id=$2`, hash("legacy"), id)
	require.NoError(t, err)
	require.NoError(t, s.maintain(ctx))
	totals(70000, 0)
	require.Empty(t, read().Policy.Frozen)

	queue("cancel")
	job, err := s.claim(ctx, p, route.Resolve(ctx, 1, cfg, true))
	require.NoError(t, err)
	totals(70000, 50000)
	require.NoError(t, s.cancelUnsent(ctx, job))
	totals(70000, 0)
	queue("crash")
	job, err = s.claim(ctx, p, route.Resolve(ctx, 1, cfg, true))
	require.NoError(t, err)
	_, err = db.Exec("UPDATE candy_probe_attempts SET expires_at=now()-interval '1 second' WHERE id=$1", job.ID)
	require.NoError(t, err)
	require.NoError(t, NewProbes(db, route).maintain(ctx))
	require.NoError(t, s.finish(ctx, job, ProbeResult{Verdict: "correct"}, "late"))
	totals(120000, 0)
	pre, err = s.Preflight(ctx, 1, cfg)
	require.NoError(t, err)
	require.Equal(t, "budget", pre.ManualBlocked)
	queue("limit")
	require.NoError(t, s.tick(ctx))
	require.EqualValues(t, 2, route.calls.Load())

	policy = read().Policy.Policy
	policy.RoutineMicros = 200000
	require.NoError(t, s.SavePolicy(ctx, policy, false))
	route.charge = 50001
	queue("overrun")
	require.NoError(t, s.tick(ctx))
	totals(170001, 0)
	view = read()
	require.Equal(t, "overrun", view.Plans[0].Blocked)
	require.False(t, view.Plans[0].Calibrated)
	require.Empty(t, view.Plans[0].Evidence)
	// Re-saving the same quote cannot resurrect an earlier successful calibration.
	p, err = s.SavePlan(ctx, 1, 7, ProbeEdit{ID: p.ID, Revision: view.Plans[0].Revision, Settings: cfg, Evidence: pre.Evidence})
	require.NoError(t, err)
	require.False(t, p.Calibrated)
}

func TestCandyUSDShadowSupply(t *testing.T) {
	db := testSimulator(t).db
	ctx := context.Background()
	s := NewProbes(db, &usdFixture{})
	v, err := s.Dashboard(ctx, 1, SimFilter{})
	require.NoError(t, err)
	cfg := v.Defaults
	cfg.Model, cfg.Group = "public", 2
	pre, err := s.Preflight(ctx, 1, cfg)
	require.NoError(t, err)
	p, err := s.SavePlan(ctx, 1, 7, ProbeEdit{Settings: cfg, Evidence: pre.Evidence})
	require.NoError(t, err)
	now := time.Now().Add(-time.Second)
	cache := cacheProof{90, 100, 30}
	raw, err := json.Marshal(feedMessage{Event: "proof", Supply: &supplyMessage{Plan: p.ID, Revision: 1, Evidence: p.Evidence, Domain: "supplier",
		Measured: now, Until: now.Add(time.Hour), Version: 1, Baseline: true, Discount: true, Price: 100, Limit: 100, Market: cache, Continuation: cache}})
	require.NoError(t, err)
	scope := FeedScope{Issuer: "account", Subject: "account/2", Account: 1}
	require.ErrorIs(t, ImportProbeFeed(ctx, db, scope, raw), ErrConflict)
	scope.Subject = "account/1"
	require.NoError(t, ImportProbeFeed(ctx, db, scope, raw))
}

func TestCandyUpgradePreservesYuanHistory(t *testing.T) {
	db := testSimulatorUpgrade(t, func(db *sql.DB) {
		_, err := db.Exec(`UPDATE candy_budget SET probe_enabled=true,probe_auto=true,probe_manual=true,daily_micros=8000000;
 INSERT INTO candy_probe_plans(account_id,settings,enabled,next_at,evidence,actor_id) VALUES (1,'{"model":"old"}',true,now(),'old',1);
 INSERT INTO candy_probe_days(day,settled,routine_settled) VALUES((now() AT TIME ZONE 'Asia/Shanghai')::date,30000,30000);
 INSERT INTO candy_probe_attempts(plan_id,revision,epoch,slot,account_id,correlation,settings,evidence,purpose,step,created_at,expires_at,
 intent_at,sent_at,completed_at,day,reserved,actual,receipt_id,verdict)
 SELECT id,revision,1,'legacy',account_id,'legacy',settings,evidence,'diagnostic',0,now(),now(),now(),now(),now(),
 (now() AT TIME ZONE 'Asia/Shanghai')::date,50000,30000,1,'correct' FROM candy_probe_plans;`)
		require.NoError(t, err)
	}).db
	v, err := NewProbes(db, &usdFixture{}).Dashboard(context.Background(), 1, SimFilter{})
	require.NoError(t, err)
	require.False(t, v.Policy.Enabled || v.Policy.Manual || v.Policy.Auto)
	require.EqualValues(t, 10000000, v.Policy.DailyMicros)
	require.EqualValues(t, 2, v.Plans[0].Revision)
	require.False(t, v.Plans[0].Settings.Enabled || v.Plans[0].Calibrated)
	require.Contains(t, string(v.History), `"currency":"CNY"`)
	require.Contains(t, string(v.History), `"actual":30000`)
	var yuan, usd int64
	require.NoError(t, db.QueryRow("SELECT settled,usd_settled FROM candy_probe_days").Scan(&yuan, &usd))
	require.EqualValues(t, 30000, yuan)
	require.Zero(t, usd)
}

func TestCandyMissingUsageBackoffAndRecovery(t *testing.T) {
	ctx := context.Background()
	db := testSimulator(t).db
	route := &usdFixture{charge: 1200, missing: true}
	s := NewProbes(db, route)
	read := func(version string) ProbeView {
		v, err := s.Dashboard(ctx, 1, SimFilter{QuestionVersion: version})
		require.NoError(t, err)
		return v
	}
	view := read("")
	policy := view.Policy.Policy
	policy.Enabled, policy.Manual, policy.Auto = true, true, true
	require.NoError(t, s.SavePolicy(ctx, policy, false))
	cfg := view.Defaults
	cfg.Group, cfg.Model = 2, "public"
	cfg.JitterPercent = 0
	preview, err := s.Preflight(ctx, 1, cfg)
	require.NoError(t, err)
	p, err := s.SavePlan(ctx, 1, 7, ProbeEdit{Settings: cfg, Evidence: preview.Evidence})
	require.NoError(t, err)
	diagnose := func(key string) {
		_, err := s.Diagnose(ctx, 1, 7, Diagnostic{ID: p.ID, Revision: p.Revision, Evidence: p.Evidence, Key: key})
		require.NoError(t, err)
		require.NoError(t, s.tick(ctx))
		p = read("").Plans[0]
	}
	diagnose("first")
	require.True(t, p.Calibrated)
	require.Equal(t, 1, p.MissingStreak)
	require.Equal(t, "21", p.Last.Answer)
	require.Equal(t, ProbeVersion, p.Settings.QuestionVersion)
	cfg.Enabled = true
	enable := func() (ProbePlan, error) {
		return s.SavePlan(ctx, 1, 7, ProbeEdit{Settings: cfg, ID: p.ID, Revision: p.Revision, Evidence: p.Evidence})
	}
	p, err = enable()
	require.NoError(t, err)
	require.NoError(t, s.tick(ctx))
	p = read("").Plans[0]
	require.Equal(t, 2, p.MissingStreak)
	require.NotNil(t, p.Next)
	require.True(t, p.Next.After(time.Now().Add(119*time.Minute)))
	_, err = db.Exec("UPDATE candy_probe_plans SET next_at=now()-interval '1 second'")
	require.NoError(t, err)
	require.NoError(t, s.tick(ctx))
	p = read("").Plans[0]
	require.Equal(t, "metering_pause", p.Blocked)
	require.False(t, p.Settings.Enabled)
	require.Nil(t, p.Next)
	_, err = enable()
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, s.tick(ctx))
	require.EqualValues(t, 3, route.calls.Load())
	cfg.MissingLimit = 4
	disabled := cfg
	disabled.Enabled = false
	p, err = s.SavePlan(ctx, 1, 7, ProbeEdit{Settings: disabled, ID: p.ID, Revision: p.Revision, Evidence: p.Evidence})
	require.NoError(t, err)
	require.True(t, p.MeteringPaused)
	_, err = enable()
	require.ErrorIs(t, err, ErrConflict)
	route.missing = false
	diagnose("recovery")
	require.Zero(t, p.MissingStreak)
	require.False(t, p.Settings.Enabled)
	require.Equal(t, "usage", p.Last.Cost)
	_, err = enable()
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE candy_probe_attempts SET settings=settings-'question_version' WHERE id=(SELECT min(id) FROM candy_probe_attempts)`)
	require.NoError(t, err)
	var history struct{ Total int }
	require.NoError(t, json.Unmarshal(read(Version).History, &history))
	require.Equal(t, 1, history.Total)
	v2 := read(ProbeVersion)
	require.NoError(t, json.Unmarshal(v2.History, &history))
	require.Equal(t, 3, history.Total)
	require.NoError(t, json.Unmarshal(read("").History, &history))
	require.Equal(t, 3, history.Total)
	require.Contains(t, string(v2.Ledger), `"conservative_micros":150000`)
	require.Contains(t, string(v2.Ledger), `"measured_micros":1200`)
}
