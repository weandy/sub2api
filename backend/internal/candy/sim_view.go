package candy

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

type SimFilter struct {
	QuestionVersion string `form:"question_version"`
	Plan            int64  `form:"plan"`
	Revision        int64  `form:"revision"`
	Event           int64  `form:"event"`
	Purpose         string `form:"purpose"`
	Days            int    `form:"days"`
	Page            int    `form:"page"`
}

type Dashboard struct {
	Policy    SimPolicy       `json:"policy"`
	Defaults  SimSettings     `json:"defaults"`
	Scenarios []string        `json:"scenarios"`
	Plans     []Plan          `json:"plans"`
	Ledger    json.RawMessage `json:"ledger"`
	History   json.RawMessage `json:"history"`
}

func (s *Simulator) Dashboard(ctx context.Context, f SimFilter) (Dashboard, error) {
	view := Dashboard{Plans: []Plan{}, Scenarios: scenarios, Defaults: SimSettings{Settings: Defaults(), Fixture: "api-a", Group: "main", Model: "astra", Protocol: "responses", Scenario: "pass", Timeout: 90, Output: 4096, Limit: 50000}}
	if f.Days == 0 {
		f.Days = 1
	}
	if f.Page == 0 {
		f.Page = 1
	}
	if f.Plan < 0 || f.Event < 0 || f.Revision < 0 || f.Page < 1 || f.Page > 100000 ||
		!slices.Contains([]int{1, 7, 30}, f.Days) || !slices.Contains([]string{"", "routine", "confirmation", "diagnostic"}, f.Purpose) {
		return view, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return view, err
	}
	defer tx.Rollback()
	if err = readPolicy(tx.QueryRowContext(ctx, policyQuery), &view.Policy); err != nil {
		return view, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+planFields+" FROM candy_sim_plans ORDER BY archived,id DESC")
	if err != nil {
		return view, err
	}
	defer rows.Close()
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return view, err
		}
		view.Plans = append(view.Plans, p)
	}
	if err = rows.Err(); err != nil {
		return view, err
	}
	var ledger, history []byte
	err = tx.QueryRowContext(ctx, `WITH pending AS (
  SELECT id,fixture,day,reserved,intent_at,completed_at,transport_reason FROM candy_sim_attempts WHERE intent_at IS NOT NULL AND actual IS NULL
 ) SELECT json_build_object('today',(now() AT TIME ZONE 'Asia/Shanghai')::date,'now',now(),
 'days',coalesce((SELECT json_agg(d ORDER BY day DESC) FROM candy_sim_days d WHERE day>=(now() AT TIME ZONE 'Asia/Shanghai')::date-29),'[]'),
 'pending',coalesce((SELECT json_agg(x) FROM (SELECT * FROM pending ORDER BY intent_at LIMIT 50) x),'[]'),
 'inflight',(SELECT count(*) FROM pending WHERE completed_at IS NULL),
 'held',(SELECT coalesce(sum(reserved),0) FROM pending),
 'cancelled',(SELECT count(*) FROM candy_sim_attempts WHERE reason='stopped' AND epoch=$1-1))`, view.Policy.Epoch).Scan(&ledger)
	if err != nil {
		return view, err
	}
	err = tx.QueryRowContext(ctx, `WITH samples AS (
 SELECT a.id,a.plan_id,a.revision,a.purpose,a.step,a.settings,a.evidence,a.event_id,a.sent_at,a.created_at,a.completed_at,
  a.verdict,a.reason,a.transport_reason,a.answer,a.replay_of,a.reserved,a.actual,a.day,a.settled_at
 FROM candy_sim_attempts a WHERE ($1::bigint=0 OR a.plan_id=$1) AND ($2::bigint=0 OR a.revision=$2)
 AND ($3::text='' OR a.purpose=$3) AND (CASE WHEN $4::bigint>0 THEN a.event_id=$4 ELSE a.created_at>=now()-$5::int*interval '24 hours' END)
 ), page AS (SELECT * FROM samples ORDER BY id DESC LIMIT 20 OFFSET $6)
 SELECT json_build_object('items',coalesce((SELECT json_agg(x ORDER BY x.id DESC) FROM page x),'[]'),
 'events',coalesce((SELECT json_agg(e ORDER BY id DESC) FROM candy_sim_events e WHERE id IN (SELECT event_id FROM page)),'[]'),
 'total',count(*),'correct',count(*) FILTER(WHERE purpose='routine' AND verdict='correct'),
 'wrong',count(*) FILTER(WHERE purpose='routine' AND verdict='wrong'),
 'unknown',count(*) FILTER(WHERE purpose='routine' AND verdict='unknown'),
 'availability',count(*) FILTER(WHERE purpose='routine' AND verdict='availability'),
 'skipped',count(*) FILTER(WHERE verdict='skipped'),
 'confirmed',count(*) FILTER(WHERE purpose='confirmation' AND step=3 AND verdict='wrong'),
 'diagnostics',count(*) FILTER(WHERE purpose='diagnostic'),
 'followups',count(*) FILTER(WHERE purpose='confirmation')) FROM samples`, f.Plan, f.Revision, f.Purpose, f.Event, f.Days, (f.Page-1)*20).Scan(&history)
	if err != nil {
		return view, err
	}
	view.Ledger, view.History = ledger, history
	return view, tx.Commit()
}
