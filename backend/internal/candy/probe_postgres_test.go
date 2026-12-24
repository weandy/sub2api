//go:build candysim

package candy

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type testProbeResolver struct{ sent atomic.Int32 }

func (r *testProbeResolver) Resolve(_ context.Context, _ int64, _ ProbeSettings, _ bool) ProbeRoute {
	return ProbeRoute{Mapped: "mapped", Fingerprint: "route", Send: func(_ context.Context, id string) (ProbeResult, string) {
		r.sent.Add(1)
		return ProbeResult{Verdict: "wrong", Answer: "29", ResponseID: "r-" + id}, "u-" + id
	}}
}

func TestCandyProbePostgres(t *testing.T) {
	ctx := context.Background()
	db := testSimulator(t).db
	resolver := new(testProbeResolver)
	s := NewProbes(db, resolver)
	read := func() ProbeView { v, err := s.Dashboard(ctx, 1, SimFilter{}); require.NoError(t, err); return v }
	exec := func(q string, args ...any) { _, err := db.Exec(q, args...); require.NoError(t, err) }
	view := read()
	require.Empty(t, view.Plans)
	require.False(t, view.Policy.Enabled)
	require.NoError(t, s.tick(ctx))
	cfg := view.Defaults
	cfg.Identity = "" // Exercise the pre-USD receipt protocol.
	require.Equal(t, 15, cfg.JitterPercent)
	cfg.JitterPercent = 0
	cfg.Group, cfg.Model, cfg.Binding = 2, "public", "grant"
	cfg.FirstSeconds, cfg.SecondSeconds = 1, 1
	pre, err := s.Preflight(ctx, 1, cfg)
	require.NoError(t, err)
	require.Equal(t, "grant_missing", pre.Blocked)
	draft, err := s.SavePlan(ctx, 1, 7, ProbeEdit{Settings: cfg})
	require.NoError(t, err)
	exec(`INSERT INTO candy_probe_grants VALUES('grant',1,'route','provider','identity','v1',50000,now()+interval '1 day',now()+interval '1 day',false)`)
	pre, err = s.Preflight(ctx, 1, cfg)
	require.NoError(t, err)
	require.Empty(t, pre.Blocked)
	policy := view.Policy.Policy
	policy.Enabled, policy.Manual, policy.Auto = true, true, true
	policy.DailyMicros, policy.RoutineMicros = 200000, 80000
	require.NoError(t, s.SavePolicy(ctx, policy, false))
	edit := ProbeEdit{ID: draft.ID, Revision: 1, Settings: cfg, Evidence: pre.Evidence}
	_, err = s.SavePlan(ctx, 2, 7, edit)
	require.ErrorIs(t, err, ErrConflict)
	plan, err := s.SavePlan(ctx, 1, 7, edit)
	require.NoError(t, err)
	d := Diagnostic{ID: plan.ID, Revision: plan.Revision, Evidence: plan.Evidence, Key: "one"}
	id, err := s.Diagnose(ctx, 1, 7, d)
	require.NoError(t, err)
	again, err := s.Diagnose(ctx, 1, 7, d)
	require.NoError(t, err)
	require.Equal(t, id, again)
	race := func() {
		errs := make(chan error, 2)
		for range 2 {
			go func() { errs <- NewProbes(db, resolver).tick(ctx) }()
		}
		for range 2 {
			require.NoError(t, <-errs)
		}
	}
	race()
	require.EqualValues(t, 1, resolver.sent.Load())
	require.Zero(t, read().Plans[0].State.Wrong)
	d.Key = "two"
	_, err = s.Diagnose(ctx, 1, 7, d)
	require.ErrorIs(t, err, ErrConflict)
	edit.Revision = plan.Revision
	edit.Settings.Enabled = true
	_, err = s.SavePlan(ctx, 1, 7, edit)
	require.ErrorIs(t, err, ErrConflict)
	bill := func(id, amount int64) {
		exec(`INSERT INTO candy_probe_receipts(issuer,subject_ref,correlation,upstream_hash,bill_ref,purpose,currency,micros,sent_day)
 SELECT issuer,subject_ref,correlation,upstream_hash,'bill-'||id,purpose,'CNY',$2,day FROM candy_probe_attempts WHERE id=$1`, id, amount)
		require.NoError(t, s.maintain(ctx))
	}
	bill(id, 30000)
	bill(id, 30000)
	require.True(t, read().Plans[0].Calibrated)
	_, err = s.SavePlan(ctx, 1, 7, edit)
	require.NoError(t, err)
	for step := 1; step <= 3; step++ {
		if step > 1 {
			time.Sleep(1050 * time.Millisecond)
		}
		race()
		require.Equal(t, step, read().Plans[0].State.Wrong)
	}
	require.NoError(t, s.tick(ctx))
	require.EqualValues(t, 4, resolver.sent.Load())
	event := read().Plans[0].State.Event
	require.Positive(t, event)
	require.NoError(t, s.Review(ctx, 1, 7, Review{ID: event, Version: 1, Label: "supported"}))
	require.ErrorIs(t, s.Review(ctx, 2, 7, Review{ID: event, Version: 2, Label: "pending"}), ErrConflict)
	other, err := s.Dashboard(ctx, 2, SimFilter{Event: event})
	require.NoError(t, err)
	require.Empty(t, other.Plans)
	require.Contains(t, string(other.History), `"items" : []`)
	var history struct {
		Items     []struct{ ID int64 }
		Confirmed int
	}
	require.NoError(t, json.Unmarshal(read().History, &history))
	require.Equal(t, 1, history.Confirmed)
	require.Len(t, history.Items, 4)
	require.NoError(t, s.SavePolicy(ctx, read().Policy.Policy, true))
	require.False(t, read().Plans[0].Settings.Enabled)
	bill(history.Items[0].ID, 0)
	bill(history.Items[1].ID, 50001)
	require.Equal(t, "overrun", read().Policy.Frozen)
	var settled, pending int64
	require.NoError(t, db.QueryRow("SELECT settled,pending FROM candy_probe_days").Scan(&settled, &pending))
	require.EqualValues(t, 80001, settled)
	require.EqualValues(t, 50000, pending)
	require.NotContains(t, string(read().History), "identity")
	require.NotContains(t, string(read().History), "correlation")
}

func TestCandyProbeRecoveryAndConflict(t *testing.T) {
	ctx := context.Background()
	db := testSimulator(t).db
	resolver := new(testProbeResolver)
	s := NewProbes(db, resolver)
	exec := func(q string, args ...any) { _, err := db.Exec(q, args...); require.NoError(t, err) }
	view, err := s.Dashboard(ctx, 1, SimFilter{})
	require.NoError(t, err)
	policy := view.Policy.Policy
	policy.Enabled, policy.Manual = true, true
	policy.DailyMicros, policy.RoutineMicros = 50000, 49999
	require.NoError(t, s.SavePolicy(ctx, policy, false))
	cfg := view.Defaults
	cfg.Identity = "" // Exercise the pre-USD receipt protocol.
	cfg.Model, cfg.Group, cfg.Binding = "public", 2, "grant"
	exec(`INSERT INTO candy_probe_grants VALUES('grant',1,'route','provider','identity','v1',50000,now()+interval '1 day',now()+interval '1 day',false)`)
	pre, err := s.Preflight(ctx, 1, cfg)
	require.NoError(t, err)
	p, err := s.SavePlan(ctx, 1, 7, ProbeEdit{Settings: cfg, Evidence: pre.Evidence})
	require.NoError(t, err)
	queue := func(key string) int64 {
		id, err := s.Diagnose(ctx, 1, 7, Diagnostic{ID: p.ID, Revision: p.Revision, Evidence: p.Evidence, Key: key})
		require.NoError(t, err)
		return id
	}
	first := queue("insufficient")
	require.NoError(t, s.tick(ctx))
	var reason string
	require.NoError(t, db.QueryRow("SELECT reason FROM candy_probe_attempts WHERE id=$1", first).Scan(&reason))
	require.Equal(t, "budget", reason)
	policy.RoutineMicros = 50000
	policy.Revision++
	require.NoError(t, s.SavePolicy(ctx, policy, false))
	route := resolver.Resolve(ctx, 1, cfg, true)
	queue("cancel")
	j, err := s.claim(ctx, p, route)
	require.NoError(t, err)
	require.Positive(t, j.ID)
	require.NoError(t, s.cancelUnsent(ctx, j))
	queue("crash")
	j, err = s.claim(ctx, p, route)
	require.NoError(t, err)
	require.Positive(t, j.ID)
	exec("UPDATE candy_probe_attempts SET expires_at=now()-interval '1 second' WHERE id=$1", j.ID)
	restarted := NewProbes(db, resolver)
	require.NoError(t, restarted.maintain(ctx))
	require.NoError(t, restarted.tick(ctx))
	require.Zero(t, resolver.sent.Load())
	var held int64
	require.NoError(t, db.QueryRow("SELECT pending FROM candy_probe_days").Scan(&held))
	require.EqualValues(t, 50000, held)
	for _, upstream := range []string{"first", "different"} {
		exec(`INSERT INTO candy_probe_receipts(issuer,subject_ref,correlation,upstream_hash,bill_ref,purpose,currency,micros,sent_day)
 SELECT issuer,subject_ref,correlation,$1,'ref',purpose,'CNY',0,day FROM candy_probe_attempts WHERE id=$2`, hash(upstream), j.ID)
		require.NoError(t, restarted.maintain(ctx))
	}
	view, err = restarted.Dashboard(ctx, 1, SimFilter{})
	require.NoError(t, err)
	require.Equal(t, "bill_conflict", view.Policy.Frozen)
	require.False(t, view.Plans[0].Calibrated)
}
