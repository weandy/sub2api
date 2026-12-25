package candy

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

const costTotals = `count(*) AS count,coalesce(sum(actual),0) AS charged,
 coalesce(sum(account_micros),0) AS estimated,count(account_micros) AS estimated_count,
 coalesce(sum(actual) FILTER (WHERE cost_status='conservative'),0) AS conservative_micros,
 coalesce(sum(actual) FILTER (WHERE cost_status IN ('usage','overrun')),0) AS measured_micros,
 count(*) FILTER (WHERE cost_status='conservative') AS missing`

type ProbeView struct {
	Policy      SimPolicy         `json:"policy"`
	Defaults    ProbeSettings     `json:"defaults"`
	Plans       []ProbePlan       `json:"plans"`
	Bindings    map[string]string `json:"bindings"`
	CanUnfreeze bool              `json:"can_unfreeze"`
	Ledger      json.RawMessage   `json:"ledger"`
	History     json.RawMessage   `json:"history"`
}

func (s *Probes) Dashboard(ctx context.Context, account int64, f SimFilter) (ProbeView, error) {
	defaults := Defaults()
	defaults.FirstSeconds, defaults.SecondSeconds, defaults.WindowMinutes = 150, 210, 15
	view := ProbeView{
		Plans: []ProbePlan{}, Bindings: map[string]string{},
		Defaults: ProbeSettings{QuestionVersion: ProbeVersion, MissingLimit: defaultMissingLimit, Settings: defaults, Identity: "account", Protocol: "responses", Timeout: 90, Output: 4096, Limit: 500000, JitterPercent: 15},
	}
	if f.Days == 0 {
		f.Days = 1
	}
	if f.Page == 0 {
		f.Page = 1
	}
	if f.QuestionVersion != "" && f.QuestionVersion != Version && f.QuestionVersion != ProbeVersion {
		return view, ErrInvalid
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
	if err = readPolicy(tx.QueryRowContext(ctx, probePolicy), &view.Policy); err != nil {
		return view, err
	}
	view.Policy.Currency = "USD"
	if view.Policy.Frozen != "" {
		if err = tx.QueryRowContext(ctx, "SELECT "+canUnfreeze).Scan(&view.CanUnfreeze); err != nil {
			return view, err
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+probeFields+" FROM candy_probe_plans p WHERE account_id=$1 ORDER BY archived,id DESC", account)
	if err != nil {
		return view, err
	}
	defer rows.Close()
	for rows.Next() {
		p, err := scanProbe(rows)
		if err != nil {
			return view, err
		}
		view.Plans = append(view.Plans, p)
	}
	if err = rows.Err(); err != nil {
		return view, err
	}
	// Old clients without a filter see one question cohort, including
	// v1-only accounts. The daily ledger always covers every version.
	if f.QuestionVersion == "" {
		f.QuestionVersion = Version
		for _, plan := range view.Plans {
			if plan.Settings.QuestionVersion == ProbeVersion {
				f.QuestionVersion = ProbeVersion
				break
			}
		}
	}
	grants, err := tx.QueryContext(ctx, `SELECT binding,price_version FROM candy_probe_grants WHERE account_id=$1 AND NOT revoked AND valid_until>now() ORDER BY binding`, account)
	if err != nil {
		return view, err
	}
	defer grants.Close()
	for grants.Next() {
		var binding, price string
		if err = grants.Scan(&binding, &price); err != nil {
			return view, err
		}
		if identifier.MatchString(binding) && identifier.MatchString(price) {
			view.Bindings[binding] = price
		}
	}
	if err = grants.Err(); err != nil {
		return view, err
	}
	var ledger, history []byte
	err = tx.QueryRowContext(ctx, `WITH pending AS (
  SELECT id,account_id,day,reserved,intent_at,completed_at,transport_reason FROM candy_probe_attempts WHERE currency='USD' AND intent_at IS NOT NULL AND actual IS NULL
 ) SELECT json_build_object('today',(now() AT TIME ZONE 'Asia/Shanghai')::date,'now',now(),
 'days',coalesce((SELECT json_agg(d ORDER BY day DESC) FROM (
 SELECT day,usd_settled AS settled,usd_pending AS pending,usd_routine_settled AS routine_settled,usd_routine_pending AS routine_pending
 FROM candy_probe_days WHERE day>=(now() AT TIME ZONE 'Asia/Shanghai')::date-29) d),'[]'),
 'summary',(SELECT row_to_json(totals) FROM (SELECT `+costTotals+` FROM candy_probe_attempts
 WHERE currency='USD' AND day=(now() AT TIME ZONE 'Asia/Shanghai')::date AND sent_at IS NOT NULL AND actual IS NOT NULL) totals),
 'pending',coalesce((SELECT json_agg(x) FROM (SELECT * FROM pending ORDER BY intent_at LIMIT 50) x),'[]'),
 'inflight',(SELECT count(*) FROM pending WHERE completed_at IS NULL),
 'held',(SELECT coalesce(sum(reserved),0) FROM pending),
 'incidents',coalesce((SELECT json_agg(i) FROM (
 SELECT b.id,b.disposition,b.micros,b.received_at,b.resolved_by,a.id AS attempt_id,a.account_id,a.day,a.reserved,a.actual,
 a.settings->>'binding' AS binding,coalesce(g.revoked,true) AS revoked
 FROM candy_probe_receipts b LEFT JOIN candy_probe_attempts a USING(correlation)
 LEFT JOIN candy_probe_grants g ON g.binding=a.settings->>'binding' AND g.account_id=a.account_id
 WHERE b.disposition IN ('overrun','bill_conflict','unmatched')
 ORDER BY (b.resolved_by IS NULL AND b.disposition<>'unmatched') DESC,(g.revoked=false) DESC NULLS LAST,b.id DESC LIMIT 50) i),'[]'),
 'cancelled',(SELECT count(*) FROM candy_probe_attempts WHERE reason='stopped' AND epoch=$1-1))`, view.Policy.Epoch).Scan(&ledger)
	if err != nil {
		return view, err
	}
	err = tx.QueryRowContext(ctx, `WITH samples AS (
 SELECT a.id,a.plan_id,a.revision,a.purpose,a.step,a.settings,a.evidence,a.event_id,a.sent_at,a.created_at,a.completed_at,
  a.verdict,a.reason,a.transport_reason,a.answer,a.replay_of,a.reserved,a.actual,a.day,a.settled_at,a.currency,a.cost_status,a.usage,a.price_version,a.account_micros
 FROM candy_probe_attempts a WHERE a.account_id=$7
 AND coalesce(nullif(a.settings->>'question_version',''),'candy-v1')=$8 AND ($1::bigint=0 OR a.plan_id=$1) AND ($2::bigint=0 OR a.revision=$2)
 AND ($3::text='' OR a.purpose=$3) AND (CASE WHEN $4::bigint>0 THEN a.event_id=$4 ELSE a.created_at>=now()-$5::int*interval '24 hours' END)
 ), page AS (SELECT * FROM samples ORDER BY id DESC LIMIT 20 OFFSET $6)
 SELECT json_build_object('items',coalesce((SELECT json_agg(x ORDER BY x.id DESC) FROM page x),'[]'),
 'costs',coalesce((SELECT json_agg(summary ORDER BY day DESC,model,purpose) FROM (
 SELECT day,settings->>'model' AS model,purpose,`+costTotals+` FROM samples
 WHERE currency='USD' AND sent_at IS NOT NULL AND actual IS NOT NULL
 GROUP BY day,settings->>'model',purpose) summary),'[]'),
 'events',coalesce((SELECT json_agg(e ORDER BY id DESC) FROM candy_probe_events e WHERE id IN (SELECT event_id FROM page)),'[]'),
 'total',count(*),'correct',count(*) FILTER(WHERE purpose='routine' AND verdict='correct'),
 'wrong',count(*) FILTER(WHERE purpose='routine' AND verdict='wrong'),
 'unknown',count(*) FILTER(WHERE purpose='routine' AND verdict='unknown'),
 'availability',count(*) FILTER(WHERE purpose='routine' AND verdict='availability'),
 'skipped',count(*) FILTER(WHERE verdict='skipped'),
 'confirmed',count(*) FILTER(WHERE purpose='confirmation' AND step=3 AND verdict='wrong'),
 'diagnostics',count(*) FILTER(WHERE purpose='diagnostic'),
 'followups',count(*) FILTER(WHERE purpose='confirmation')) FROM samples`, f.Plan, f.Revision, f.Purpose, f.Event, f.Days, (f.Page-1)*20, account, f.QuestionVersion).Scan(&history)
	if err != nil {
		return view, err
	}
	view.Ledger, view.History = ledger, history
	return view, tx.Commit()
}
