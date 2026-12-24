//go:build candysim

package candy

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Opt-in local PostgreSQL cluster with a disposable candy_local role.
func testSimulator(t *testing.T) *Simulator {
	t.Helper()
	return testSimulatorUpgrade(t, nil)
}

func testSimulatorUpgrade(t *testing.T, beforeUSD func(*sql.DB)) *Simulator {
	t.Helper()
	if os.Getenv("CANDY_TEST_PORT") == "" {
		t.Skip("requires a dedicated local PostgreSQL cluster")
	}
	port, err := strconv.Atoi(os.Getenv("CANDY_TEST_PORT"))
	require.NoError(t, err)
	dsn := fmt.Sprintf("host=127.0.0.1 port=%d user=candy_local sslmode=disable dbname=", port)
	admin, err := sql.Open("postgres", dsn+"postgres")
	require.NoError(t, err)
	defer admin.Close()
	require.Nil(t, ProvideSimulator(admin))
	name := fmt.Sprintf("candy_sim_test_%d", time.Now().UnixNano())
	_, err = admin.Exec("CREATE DATABASE " + name)
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn+name)
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	for _, file := range []string{"254_candy_offline_observation", "255_candy_simulation", "256_candy_probe", "257_candy_feed", "258_candy_shadow", "259_candy_probe_usd"} {
		if file == "259_candy_probe_usd" && beforeUSD != nil {
			beforeUSD(db)
		}
		ddl, err := os.ReadFile("../../migrations/" + file + ".sql")
		require.NoError(t, err)
		for range 2 {
			_, err = db.Exec(string(ddl))
			require.NoError(t, err)
		}
		if file == "254_candy_offline_observation" {
			_, err = db.Exec(`INSERT INTO candy_rules(account_id,model,target,settings,state) VALUES(1,'astra','{}','{"enabled":true}','{"wrong":3}')`)
			require.NoError(t, err)
		}
	}
	s := ProvideSimulator(db)
	require.NotNil(t, s)
	return s
}

func TestCandySimulationPostgres(t *testing.T) {
	ctx := context.Background()
	s := testSimulator(t)
	read := func() Dashboard { v, err := s.Dashboard(ctx, SimFilter{}); require.NoError(t, err); return v }
	require.Empty(t, read().Plans)
	require.NoError(t, s.tick(ctx))
	p := read().Policy.Policy
	require.False(t, p.Enabled)
	p.Enabled, p.Auto, p.Manual = true, true, true
	require.NoError(t, s.SavePolicy(ctx, p, false))
	require.ErrorIs(t, s.SavePolicy(ctx, p, false), ErrConflict)
	cfg := testSettings()
	cfg.FirstSeconds, cfg.SecondSeconds = 1, 1
	cfg.Scenario = "recover"
	draft, err := s.SavePlan(ctx, 7, EditPlan{Settings: cfg})
	require.NoError(t, err)
	manual := Diagnostic{ID: draft.ID, Revision: 1, Evidence: draft.Evidence, Key: "one"}
	id, err := s.Diagnose(ctx, 7, manual)
	require.NoError(t, err)
	retry, err := s.Diagnose(ctx, 7, manual)
	require.NoError(t, err)
	require.Equal(t, id, retry)
	manual.Revision++
	_, err = s.Diagnose(ctx, 7, manual)
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, s.tick(ctx))
	require.Zero(t, read().Plans[0].State.Wrong)
	cfg.Enabled = true
	plan, err := s.SavePlan(ctx, 7, EditPlan{ID: draft.ID, Revision: 1, Settings: cfg})
	require.NoError(t, err)
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- newSimulator(s.db).tick(ctx) }()
	}
	for range 2 {
		require.NoError(t, <-results)
	}
	require.Equal(t, 1, read().Plans[0].State.Wrong)
	for step := 2; step <= 3; step++ {
		time.Sleep(1050 * time.Millisecond)
		require.NoError(t, newSimulator(s.db).tick(ctx))
		require.Equal(t, step, read().Plans[0].State.Wrong)
	}
	view := read()
	var history struct{ Confirmed, Diagnostics, Followups int }
	var ledger struct{ Days []struct{ Settled int64 } }
	require.NoError(t, json.Unmarshal(view.History, &history))
	require.Equal(t, 1, history.Confirmed)
	require.Equal(t, 1, history.Diagnostics)
	require.Equal(t, 2, history.Followups)
	require.NoError(t, json.Unmarshal(view.Ledger, &ledger))
	require.Equal(t, int64(120000), ledger.Days[0].Settled)
	event := view.Plans[0].State.Event
	review := Review{ID: event, Version: 1, Label: "supported"}
	require.NoError(t, s.Review(ctx, 7, review))
	require.ErrorIs(t, s.Review(ctx, 7, review), ErrConflict)
	_, err = s.db.Exec("UPDATE candy_sim_plans SET next_at=now()")
	require.NoError(t, err)
	require.NoError(t, s.tick(ctx))
	require.Zero(t, read().Plans[0].State.Wrong)
	require.Contains(t, string(read().History), `"status":"passed"`)
	_, err = s.db.Exec("UPDATE candy_sim_plans SET next_at=now()")
	require.NoError(t, err)
	d, err := s.claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, d)
	require.NoError(t, s.markSent(ctx, d))
	require.ErrorIs(t, s.markSent(ctx, d), ErrConflict)
	cfg.Enabled = false
	_, err = s.SavePlan(ctx, 7, EditPlan{ID: plan.ID, Revision: plan.Revision, Settings: cfg})
	require.NoError(t, err)
	for range 2 {
		require.NoError(t, s.finish(ctx, *d, d.execute(ctx)))
	}
	require.NoError(t, s.maintain(ctx))
	require.Contains(t, string(read().History), `"reason":"stale"`)
	require.Zero(t, read().Plans[0].State.Wrong)
}

func TestCandySimBudgetPostgres(t *testing.T) {
	ctx := context.Background()
	s := testSimulator(t)
	p := Policy{Budget: Budget{Revision: 1, DailyMicros: 50000, RoutineMicros: 50000}, Enabled: true, Manual: true, Concurrency: 2, PendingHours: 24}
	require.NoError(t, s.SavePolicy(ctx, p, false))
	queue := func(fixture, key string) {
		cfg := testSettings()
		cfg.Fixture = fixture
		plan, err := s.SavePlan(ctx, 7, EditPlan{Settings: cfg})
		require.NoError(t, err)
		_, err = s.Diagnose(ctx, 7, Diagnostic{ID: plan.ID, Revision: 1, Evidence: plan.Evidence, Key: key})
		require.NoError(t, err)
	}
	queue("api-a", "a")
	queue("api-b", "b")
	jobs := make(chan *Dispatch, 2)
	errs := make(chan error, 2)
	for range 2 {
		go func() { d, err := s.claim(ctx); errs <- err; jobs <- d }()
	}
	for range 2 {
		require.NoError(t, <-errs)
	}
	first, second := <-jobs, <-jobs
	if first == nil {
		first, second = second, first
	}
	require.NotNil(t, first)
	require.Nil(t, second)
	_, err := s.db.Exec("UPDATE candy_sim_attempts SET expires_at=now()-interval '1 second' WHERE id=$1", first.ID)
	require.NoError(t, err)
	require.NoError(t, s.maintain(ctx))
	require.ErrorIs(t, s.markSent(ctx, first), ErrConflict)
	check := func(pending, settled int64) {
		var a, b int64
		require.NoError(t, s.db.QueryRow("SELECT sum(pending),sum(settled) FROM candy_sim_days").Scan(&a, &b))
		require.Equal(t, pending, a)
		require.Equal(t, settled, b)
	}
	check(50000, 0)
	p.Revision++
	require.NoError(t, s.SavePolicy(ctx, p, true))
	for range 2 {
		require.NoError(t, s.write(ctx, func(tx *simTx) error { return tx.settle(first.ID, 30000) }))
	}
	check(0, 30000)
	p.Revision++
	p.DailyMicros, p.RoutineMicros = 79999, 79999
	require.NoError(t, s.SavePolicy(ctx, p, false))
	queue("oauth", "c")
	require.NoError(t, s.tick(ctx))
	check(0, 30000)
	var skips int
	require.NoError(t, s.db.QueryRow("SELECT count(*) FROM candy_sim_attempts WHERE reason='budget'").Scan(&skips))
	require.Equal(t, 2, skips)
}

func TestCandySimLateBillsPostgres(t *testing.T) {
	ctx := context.Background()
	s := testSimulator(t)
	p := Policy{Budget: Budget{Revision: 1, DailyMicros: 10000000, RoutineMicros: 7000000}, Enabled: true, Manual: true, Concurrency: 1, PendingHours: 1}
	require.NoError(t, s.SavePolicy(ctx, p, false))
	send := func(scenario, model string) int64 {
		cfg := testSettings()
		cfg.Scenario, cfg.Model = scenario, model
		plan, err := s.SavePlan(ctx, 7, EditPlan{Settings: cfg})
		require.NoError(t, err)
		id, err := s.Diagnose(ctx, 7, Diagnostic{ID: plan.ID, Revision: 1, Evidence: plan.Evidence, Key: scenario})
		require.NoError(t, err)
		require.NoError(t, s.tick(ctx))
		return id
	}
	id := send("late_bill", "astra")
	// Move the reservation and original send timestamps together across a Beijing day.
	_, err := s.db.Exec(`UPDATE candy_sim_days SET pending=0,routine_pending=0;
 INSERT INTO candy_sim_days(day,pending,routine_pending) SELECT day-1,50000,50000 FROM candy_sim_days;
 UPDATE candy_sim_attempts SET day=day-1,created_at=created_at-interval '1 day',
 intent_at=intent_at-interval '1 day',sent_at=sent_at-interval '1 day',completed_at=completed_at-interval '1 day'`)
	require.NoError(t, err)
	require.NoError(t, s.maintain(ctx))
	var amount int64
	require.NoError(t, s.db.QueryRow("SELECT settled FROM candy_sim_days WHERE day=(SELECT day FROM candy_sim_attempts WHERE id=$1)", id).Scan(&amount))
	require.Equal(t, int64(30000), amount)
	id = send("free", "luna")
	require.NoError(t, s.db.QueryRow("SELECT actual FROM candy_sim_attempts WHERE id=$1", id).Scan(&amount))
	require.Zero(t, amount)
	send("overrun", "terra")
	view, err := s.Dashboard(ctx, SimFilter{})
	require.NoError(t, err)
	require.False(t, view.Policy.Enabled)
	require.Equal(t, "overrun", view.Policy.Frozen)
	p.Revision = view.Policy.Revision
	require.ErrorIs(t, s.SavePolicy(ctx, p, false), ErrInvalid)
	require.NoError(t, s.Acknowledge(ctx, p.Revision))
	view, err = s.Dashboard(ctx, SimFilter{})
	require.NoError(t, err)
	require.Empty(t, view.Policy.Frozen)
	require.False(t, view.Policy.Enabled)
}

func TestCandySimReplayAndStopPostgres(t *testing.T) {
	ctx := context.Background()
	s := testSimulator(t)
	p := Policy{Budget: Budget{Revision: 1, DailyMicros: 10000000, RoutineMicros: 7000000}, Enabled: true, Manual: true, Concurrency: 1, PendingHours: 1}
	require.NoError(t, s.SavePolicy(ctx, p, false))
	cfg := testSettings()
	cfg.Scenario = "replay"
	plan, err := s.SavePlan(ctx, 7, EditPlan{Settings: cfg})
	require.NoError(t, err)
	queue := func(key string) int64 {
		id, err := s.Diagnose(ctx, 7, Diagnostic{ID: plan.ID, Revision: 1, Evidence: plan.Evidence, Key: key})
		require.NoError(t, err)
		return id
	}
	first := queue("one")
	require.NoError(t, s.tick(ctx))
	second := queue("two")
	require.NoError(t, s.tick(ctx))
	var prior int64
	require.NoError(t, s.db.QueryRow("SELECT replay_of FROM candy_sim_attempts WHERE id=$1 AND verdict='unknown' AND reason='replay' AND actual=30000", second).Scan(&prior))
	require.Equal(t, first, prior)
	queue("three")
	d, err := s.claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, d)
	p.Revision++
	require.NoError(t, s.SavePolicy(ctx, p, true))
	require.NoError(t, s.markSent(ctx, d))
	require.True(t, d.Sent.IsZero())
	var pending, settled int64
	require.NoError(t, s.db.QueryRow("SELECT sum(pending),sum(settled) FROM candy_sim_days").Scan(&pending, &settled))
	require.Zero(t, pending)
	require.Equal(t, int64(60000), settled)
}

func TestCandySimUncertainPostgres(t *testing.T) {
	ctx := context.Background()
	s := testSimulator(t)
	p := Policy{Budget: Budget{Revision: 1, DailyMicros: 10000000, RoutineMicros: 7000000}, Enabled: true, Manual: true, Concurrency: 1, PendingHours: 1}
	save := func() { require.NoError(t, s.SavePolicy(ctx, p, false)); p.Revision++ }
	save()
	cfg := testSettings()
	plan, err := s.SavePlan(ctx, 7, EditPlan{Settings: cfg})
	require.NoError(t, err)
	queued := func(key string) *Dispatch {
		_, err := s.Diagnose(ctx, 7, Diagnostic{ID: plan.ID, Revision: plan.Revision, Evidence: plan.Evidence, Key: key})
		require.NoError(t, err)
		d, err := s.claim(ctx)
		require.NoError(t, err)
		require.NotNil(t, d)
		return d
	}
	d := queued("revoked")
	p.Manual = false
	save()
	p.Manual = true
	save()
	require.ErrorIs(t, s.markSent(ctx, d), ErrConflict)
	for _, reason := range []string{"timeout", "dispatch_uncertain"} {
		d = queued(reason)
		require.NoError(t, s.markSent(ctx, d))
		require.NoError(t, s.SavePolicy(ctx, p, true))
		p.Revision++
		if reason == "timeout" {
			require.NoError(t, s.finish(ctx, *d, ProbeResult{Verdict: "availability", Reason: reason}))
		} else {
			_, err = s.db.Exec("UPDATE candy_sim_attempts SET expires_at=now()-interval '1 second' WHERE id=$1", d.ID)
			require.NoError(t, err)
		}
		for range 2 {
			require.NoError(t, s.maintain(ctx))
		}
		var pending int64
		require.NoError(t, s.db.QueryRow("SELECT sum(pending) FROM candy_sim_days").Scan(&pending))
		require.Equal(t, int64(50000), pending)
		for range 2 {
			require.NoError(t, s.DeliverReceipt(ctx, d.ID))
		}
		require.NoError(t, s.db.QueryRow("SELECT sum(pending) FROM candy_sim_days").Scan(&pending))
		require.Zero(t, pending)
		save()
		cfg.Fixture = "api-b"
		plan, err = s.SavePlan(ctx, 7, EditPlan{ID: plan.ID, Revision: plan.Revision + 1, Settings: cfg})
		require.NoError(t, err)
	}
}
