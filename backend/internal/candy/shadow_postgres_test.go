//go:build candysim

package candy

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type shadowFixture struct{ at time.Time }

func (f shadowFixture) Resolve(_ context.Context, _ int64, _ ProbeSettings, acquire bool) ProbeRoute {
	if acquire {
		panic("shadow reserved a slot")
	}
	return ProbeRoute{AccountUpdatedAt: f.at, Mapped: "direct", Fingerprint: "route", CheckSnapshot: func(context.Context, *sql.Tx) bool { return true }}
}

func TestCandyShadowPostgres(t *testing.T) {
	db := testSimulator(t).db
	ctx := context.Background()
	now := time.Now().Add(-time.Second)
	s := NewProbes(db, shadowFixture{now})
	s.Shadow.queue = make(chan *ShadowAttempt, 8)
	exec := func(q string, args ...any) { _, err := db.Exec(q, args...); require.NoError(t, err) }
	read := func() ShadowView { v, err := s.ShadowHistory(ctx, 1, 0, 1); require.NoError(t, err); return v }
	cfg := read().Settings
	require.False(t, cfg.Enabled)
	cfg.Enabled = true
	cfg.Sample = 100
	cfg.Drill = true
	require.ErrorIs(t, s.SaveShadow(ctx, 1, 7, cfg), ErrConflict)
	exec("UPDATE candy_budget SET probe_enabled=true,probe_auto=true")
	exec("INSERT INTO candy_probe_days(day) VALUES(current_date)")
	for id := int64(1); id <= 2; id++ {
		binding := fmt.Sprintf("probe-%d", id)
		exec(`INSERT INTO candy_probe_grants VALUES($1,$2,'route','oauth','identity','v1',50000,now()+interval '1 day',now()+interval '1 day',false)`, binding, id)
		settings := ProbeSettings{Settings: Defaults(), Group: 7, Model: "public", Binding: binding, Protocol: "responses", Timeout: 90, Output: 4096, Limit: 50000}
		pre, err := s.Preflight(ctx, id, settings)
		require.NoError(t, err)
		require.NotEmpty(t, pre.Evidence)
		plan, err := s.SavePlan(ctx, id, 7, ProbeEdit{Settings: settings, Evidence: pre.Evidence})
		require.NoError(t, err)
		require.Equal(t, id, plan.ID)
		exec(`UPDATE candy_probe_plans SET enabled=true WHERE id=$1`, id)
		exec(`INSERT INTO candy_probe_attempts(plan_id,revision,epoch,slot,account_id,correlation,settings,evidence,purpose,step,created_at,expires_at,intent_at,sent_at,completed_at,day,reserved,actual,receipt_id,verdict)
 SELECT id,revision,1,'d'||id,account_id,'d'||id,settings,evidence,'diagnostic',0,now(),now(),now(),now(),now(),current_date,100,50,id,'correct' FROM candy_probe_plans WHERE id=$1`, id)
		cache := cacheProof{90, 100, 30}
		msg := feedMessage{Event: "proof", Supply: &supplyMessage{Plan: id, Revision: 1, Evidence: plan.Evidence, Domain: binding, Measured: now, Until: now.Add(time.Hour), Version: 1, Baseline: true, Discount: true, Price: 100, Limit: 100, Market: cache, Continuation: cache}}
		scope := FeedScope{Issuer: "oauth", Subject: "identity", Account: id}
		send := func() error {
			raw, err := json.Marshal(msg)
			require.NoError(t, err)
			return ImportProbeFeed(ctx, db, scope, raw)
		}
		scope.Subject = "unrelated"
		require.ErrorIs(t, send(), ErrConflict)
		scope.Subject = "identity"
		require.NoError(t, send())
		require.NoError(t, send())
		msg.Supply.Domain = "unknown"
		msg.Event = "invalid"
		require.ErrorIs(t, send(), ErrInvalid)
		msg.Supply.Domain = binding
		require.ErrorIs(t, send(), ErrConflict)
	}
	exec(`INSERT INTO candy_probe_events(plan_id,revision,first_at,deadline,confirmed_at,status)
 VALUES(1,1,now()-interval '12 minutes',now()-interval '2 minutes',now()-interval '3 minutes','confirmed')`)
	exec(`UPDATE candy_probe_plans SET state='{"wrong":3,"event":1}' WHERE id=1`)
	attempt := func(slot, verdict string) {
		exec(`INSERT INTO candy_probe_attempts(plan_id,revision,epoch,slot,account_id,correlation,settings,evidence,purpose,step,created_at,expires_at,sent_at,completed_at,verdict)
 SELECT id,revision,1,$1,account_id,$1,settings,evidence,'routine',1,now(),now(),now(),now(),$2 FROM candy_probe_plans WHERE id=2`, slot, verdict)
	}
	attempt("pass", "correct")
	require.NoError(t, s.SaveShadow(ctx, 1, 7, cfg))
	require.ErrorIs(t, s.SaveShadow(ctx, 1, 7, cfg), ErrConflict)
	require.NoError(t, s.refreshShadow(ctx))
	require.True(t, s.Shadow.Watching(1))
	require.False(t, s.Shadow.Watching(2))
	begin := func() *ShadowAttempt {
		return s.Shadow.Begin(1, 7, now, "public", "responses", ShadowOrder{Path: "legacy", Remaining: 1, Candidates: []ShadowCandidate{{Account: 2, Known: true, Updated: now, Capacity: 2}}})
	}
	before := begin()
	attempt("unknown", "unknown")
	require.NoError(t, s.refreshShadow(ctx))
	before.Submit("responses", "high", "direct", "")
	begin().Submit("responses", "high", "direct", "")
	s.flushShadow(ctx)
	v := read()
	require.EqualValues(t, 2, v.Total)
	require.EqualValues(t, 1, v.Switch, string(v.Items))
	require.EqualValues(t, 1, v.Unknown)
	require.EqualValues(t, 2, v.DrillTotal)
	require.EqualValues(t, 1, v.DrillSwitch)
	require.EqualValues(t, 1, v.DrillUnknown)
	require.EqualValues(t, 2, v.DrillSpare)
	require.Contains(t, string(v.Items), "quality")
	require.NotContains(t, string(v.Items), "identity")
	require.NotContains(t, string(v.Items), Prompt)
	filtered, err := s.ShadowHistory(ctx, 1, 2, 30)
	require.NoError(t, err)
	require.Zero(t, filtered.Total)
	exec(`UPDATE candy_probe_events SET status='closed' WHERE id=1`)
	exec(`UPDATE candy_probe_plans SET state='{}' WHERE id=1`)
	attempt("pass-again", "correct")
	require.NoError(t, s.refreshShadow(ctx))
	begin().Submit("responses", "high", "direct", "")
	noEvent := (<-s.Shadow.queue).decide()
	require.Equal(t, "no_event", noEvent.Reason)
	require.Equal(t, "switch", noEvent.Drill.Outcome)
	require.EqualValues(t, 2, noEvent.Drill.Proposed)
	require.EqualValues(t, 1, noEvent.Proposed)
	exec(`UPDATE candy_probe_plans SET state='{"event":1}' WHERE id=1`)
	exec(`UPDATE candy_probe_events SET status='confirmed',label='false_positive' WHERE id=1`)
	require.NoError(t, s.refreshShadow(ctx))
	a := begin()
	a.Submit("responses", "high", "direct", "")
	require.Equal(t, "review", (<-s.Shadow.queue).decide().Reason)
	begin().Submit("responses", "high", "direct", "")
	cfg = v.Settings
	cfg.Enabled = false
	require.NoError(t, s.SaveShadow(ctx, 1, 7, cfg))
	s.flushShadow(ctx)
	require.NoError(t, s.refreshShadow(ctx))
	require.False(t, s.Shadow.Watching(1))
	require.EqualValues(t, 1, read().Dropped)
	require.EqualValues(t, 2, read().Total)
}
