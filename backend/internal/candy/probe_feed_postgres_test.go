//go:build candysim

package candy

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type feedResolver struct{ verified time.Time }

func (f feedResolver) Resolve(_ context.Context, _ int64, _ ProbeSettings, _ bool) ProbeRoute {
	return ProbeRoute{Fingerprint: hash("route"), Mapped: "mapped", VerifiedAt: &f.verified, RequestIDHeader: "X-Oneapi-Request-Id",
		Send: func(context.Context, string) (ProbeResult, string) {
			return ProbeResult{ResponseID: "unique", Verdict: "correct", Answer: "21"}, "oneapi-id"
		}}
}

func TestCandyScopedFeedAndUnfreeze(t *testing.T) {
	ctx := context.Background()
	db := testSimulator(t).db
	now := time.Now().UTC().Truncate(time.Microsecond)
	resolver := feedResolver{now}
	s := NewProbes(db, resolver)
	scope := FeedScope{Issuer: "a6", Account: 1, Subject: "dedicated", A6TokenName: "probe"}
	submit := func(m feedMessage) error {
		raw, err := json.Marshal(m)
		require.NoError(t, err)
		return ImportProbeFeed(ctx, db, scope, raw)
	}
	view := func() ProbeView {
		v, err := s.Dashboard(ctx, 1, SimFilter{})
		require.NoError(t, err)
		return v
	}
	g := grantMessage{revocation: revocation{"main", 1}, Route: hash("route"), Price: "v1", Cap: 50000, Until: now.Add(24 * time.Hour), Feed: now.Add(time.Hour), Verified: &now}
	require.NoError(t, submit(feedMessage{Event: "early", Revoke: &revocation{"delayed", 2}}))
	delayed := g
	delayed.Binding = "delayed"
	require.ErrorIs(t, submit(feedMessage{Event: "stale", Grant: &delayed}), ErrConflict)
	grant := feedMessage{Event: "grant", Grant: &g}
	require.NoError(t, submit(grant))
	require.NoError(t, submit(grant))
	g.Cap++
	require.ErrorIs(t, submit(grant), ErrConflict)
	g.Cap--
	g.Revision++
	grant.Event = "heartbeat"
	scope.Account = 2
	require.ErrorIs(t, submit(grant), ErrConflict)
	scope.Account = 1
	require.NoError(t, submit(grant))
	cfg := view().Defaults
	cfg.Identity = "" // Exercise the pre-USD receipt protocol.
	cfg.Binding, cfg.Model, cfg.Group = "main", "public", 2
	policy := view().Policy.Policy
	policy.Enabled, policy.Auto, policy.Manual = true, true, true
	require.NoError(t, s.SavePolicy(ctx, policy, false))
	pre, err := s.Preflight(ctx, 1, cfg)
	require.NoError(t, err)
	require.Empty(t, pre.Blocked)
	plan, err := s.SavePlan(ctx, 1, 5, ProbeEdit{Settings: cfg, Evidence: pre.Evidence})
	require.NoError(t, err)
	_, err = s.Diagnose(ctx, 1, 5, Diagnostic{ID: plan.ID, Revision: 1, Key: "once", Evidence: pre.Evidence})
	require.NoError(t, err)
	quota := int64(25000)
	a6 := &a6Cost{Token: "probe", Quota: &quota, Other: `{"channel_ratio_snapshot":{"exchange_rate":"1.000001"}}`}
	bill := feedMessage{Event: "bill", Receipt: &receiptMessage{Request: "oneapi-id", Bill: "external", Currency: "CNY", A6: a6}}
	require.ErrorIs(t, submit(bill), ErrConflict)
	require.NoError(t, s.tick(ctx))
	scope.Subject = "unrelated"
	require.ErrorIs(t, submit(bill), ErrConflict)
	scope.Subject = "dedicated"
	scope.A6TokenName = "other"
	require.ErrorIs(t, submit(bill), ErrInvalid)
	scope.A6TokenName = "probe"
	row := []byte(`{"type":2,"id":324,"request_id":"oneapi-id","token_name":"probe","quota":25000,"other":"{\"channel_ratio_snapshot\":{\"exchange_rate\":1.000001}}"}`)
	require.NoError(t, ImportA6Row(ctx, db, scope, row))
	require.NoError(t, ImportA6Row(ctx, db, scope, row))
	require.NoError(t, s.maintain(ctx))
	frozen := view()
	require.Equal(t, "overrun", frozen.Policy.Frozen)
	require.False(t, frozen.CanUnfreeze)
	require.Contains(t, string(frozen.Ledger), "50001")
	require.NotContains(t, string(frozen.Ledger), "oneapi-id")
	require.ErrorIs(t, s.Unfreeze(ctx, 5, frozen.Policy.Revision), ErrConflict)
	var incident int64
	require.NoError(t, db.QueryRow("SELECT id FROM candy_probe_receipts WHERE disposition='overrun'").Scan(&incident))
	quota = 10000
	bill.Event = "fix"
	bill.Receipt.Resolve = incident
	require.NoError(t, submit(bill))
	require.NoError(t, submit(bill))
	require.False(t, view().CanUnfreeze)
	require.NoError(t, submit(feedMessage{Event: "stop", Revoke: &revocation{"main", 3}}))
	g.Revision = 4
	grant.Event = "revive"
	require.ErrorIs(t, submit(grant), ErrConflict)
	ready := view()
	require.True(t, ready.CanUnfreeze)
	require.False(t, ready.Plans[0].Calibrated)
	require.ErrorIs(t, s.Unfreeze(ctx, 5, frozen.Policy.Revision), ErrConflict)
	require.NoError(t, s.Unfreeze(ctx, 5, ready.Policy.Revision))
	require.ErrorIs(t, s.Unfreeze(ctx, 5, ready.Policy.Revision), ErrConflict)
	done := view()
	require.Empty(t, done.Policy.Frozen)
	require.False(t, done.Policy.Enabled || done.Policy.Manual || done.Policy.Auto || done.Plans[0].Settings.Enabled)
	var total, ordinary, pending, actor int64
	require.NoError(t, db.QueryRow("SELECT settled,routine_settled,pending FROM candy_probe_days").Scan(&total, &ordinary, &pending))
	require.EqualValues(t, 20001, total)
	require.Equal(t, total, ordinary)
	require.Zero(t, pending)
	require.NoError(t, db.QueryRow("SELECT actor_id FROM candy_probe_unfreezes").Scan(&actor))
	require.EqualValues(t, 5, actor)
}

func TestCandyFeedDFAndOAuth(t *testing.T) {
	db := testSimulator(t).db
	ctx := context.Background()
	for n, issuer := range []string{"df", "oauth"} {
		scope := FeedScope{Issuer: issuer, Subject: "subject", Account: int64(n + 1)}
		id := "up-" + issuer
		_, err := db.Exec(`INSERT INTO candy_probe_plans(account_id,settings,evidence,actor_id) VALUES($1,'{}','v1',1)`, scope.Account)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO candy_probe_days(day,pending,routine_pending) VALUES('2025-01-01',50000,50000)
   ON CONFLICT(day) DO UPDATE SET pending=candy_probe_days.pending+50000,routine_pending=candy_probe_days.routine_pending+50000`)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO candy_probe_attempts(plan_id,revision,epoch,slot,account_id,correlation,issuer,subject_ref,settings,evidence,purpose,step,created_at,intent_at,sent_at,expires_at,day,reserved)
   VALUES($1,1,1,$2,$1,$2,$2,'subject','{}','v1','routine',1,now(),now(),now(),now()+interval '1 min','2025-01-01',50000)`, scope.Account, issuer)
		require.NoError(t, err)
		amount := int64(30000)
		msg := feedMessage{Event: "proof", Receipt: &receiptMessage{Request: id, Correlation: issuer, Bill: "bill", Currency: "CNY", Micros: &amount}}
		raw, err := json.Marshal(msg)
		require.NoError(t, err)
		require.NoError(t, ImportProbeFeed(ctx, db, scope, raw))
		s := NewProbes(db, nil)
		require.NoError(t, s.maintain(ctx))
		_, err = db.Exec("UPDATE candy_probe_attempts SET completed_at=now() WHERE account_id=$1 AND actual IS NULL", scope.Account)
		require.NoError(t, err)
		require.NoError(t, s.maintain(ctx))
	}
	var settled, pending int64
	require.NoError(t, db.QueryRow("SELECT settled,pending FROM candy_probe_days WHERE day='2025-01-01'").Scan(&settled, &pending))
	require.EqualValues(t, 60000, settled)
	require.Zero(t, pending)
	s := NewProbes(db, nil)
	scope := FeedScope{Issuer: "df", Account: 1, Subject: "subject"}
	submit := func(event string, r receiptMessage) error {
		raw, err := json.Marshal(feedMessage{Event: event, Receipt: &r})
		require.NoError(t, err)
		return ImportProbeFeed(ctx, db, scope, raw)
	}
	_, err := db.Exec(`INSERT INTO candy_probe_attempts(plan_id,revision,epoch,slot,account_id,correlation,issuer,subject_ref,settings,evidence,purpose,step,created_at,intent_at,sent_at,expires_at,day,reserved,completed_at)
 SELECT plan_id,revision,epoch,'second',account_id,'second',issuer,subject_ref,settings,evidence,purpose,step,now(),now(),now(),now(),day,reserved,now()
 FROM candy_probe_attempts WHERE issuer='df'`)
	require.NoError(t, err)
	_, err = db.Exec("UPDATE candy_probe_days SET pending=50000,routine_pending=50000")
	require.NoError(t, err)
	amount := int64(100)
	require.NoError(t, submit("repeat", receiptMessage{Bill: "other-bill", Correlation: "second", Request: "up-df", Currency: "CNY", Micros: &amount}))
	require.NoError(t, s.maintain(ctx))
	var incident int64
	require.NoError(t, db.QueryRow("SELECT id FROM candy_probe_receipts WHERE disposition='bill_conflict'").Scan(&incident))
	zero := int64(0)
	proof := receiptMessage{Bill: "no-charge", Currency: "CNY", Micros: &zero, NoCharge: true, Resolve: incident}
	require.ErrorIs(t, submit("unbound", proof), ErrInvalid)
	proof.Correlation = "second"
	require.NoError(t, submit("proof2", proof))
	require.NoError(t, db.QueryRow("SELECT settled,pending FROM candy_probe_days WHERE day='2025-01-01'").Scan(&settled, &pending))
	require.EqualValues(t, 60000, settled)
	require.Zero(t, pending)
}
