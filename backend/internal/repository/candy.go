package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/candy"
)

type candyStore struct{ db *sql.DB }

func NewCandyStore(db *sql.DB) candy.Store { return &candyStore{db: db} }

const candyFields = `id, revision, target, settings, state`

func scanCandyRule(row interface{ Scan(...any) error }) (candy.Rule, error) {
	var rule candy.Rule
	var target, settings, state []byte
	if err := row.Scan(&rule.ID, &rule.Revision, &target, &settings, &state); err != nil {
		return rule, err
	}
	if err := json.Unmarshal(target, &rule.Target); err != nil {
		return rule, err
	}
	if err := json.Unmarshal(settings, &rule.Settings); err != nil {
		return rule, err
	}
	err := json.Unmarshal(state, &rule.State)
	return rule, err
}

func (s *candyStore) Overview(ctx context.Context, accountID int64) (candy.Overview, error) {
	data := candy.Overview{Defaults: candy.Defaults(), Version: candy.Version, Prompt: candy.Prompt, Rules: []candy.Rule{}}
	// Upper bound for routine slots in a Beijing calendar day. No balance is debited.
	var now time.Time
	err := s.db.QueryRowContext(ctx, `SELECT revision,daily_micros,routine_micros,now(),
 (SELECT COALESCE(SUM(CEIL(1440.0 / (settings->>'interval_minutes')::int) *
 (settings->>'estimate_micros')::bigint),0) FROM candy_rules WHERE (settings->>'enabled')::boolean)
 FROM candy_budget WHERE singleton`).Scan(&data.Budget.Revision, &data.Budget.DailyMicros, &data.Budget.RoutineMicros, &now, &data.ForecastMicros)
	if err != nil {
		return data, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+candyFields+` FROM candy_rules WHERE account_id=$1 ORDER BY id`, accountID)
	if err != nil {
		return data, err
	}
	defer rows.Close()
	for rows.Next() {
		rule, err := scanCandyRule(rows)
		if err != nil {
			return data, err
		}
		rule.State.Expire(now)
		data.Rules = append(data.Rules, rule)
	}
	return data, rows.Err()
}

func (s *candyStore) SaveBudget(ctx context.Context, b candy.Budget) (candy.Budget, error) {
	if !b.Valid() {
		return b, candy.ErrInvalid
	}
	err := s.db.QueryRowContext(ctx, `UPDATE candy_budget SET daily_micros=$1,routine_micros=$2,
 revision=revision+1 WHERE singleton AND revision=$3
 AND (NOT probe_enabled OR (daily_micros >= $1 AND routine_micros >= $2)) RETURNING revision`, b.DailyMicros, b.RoutineMicros, b.Revision).Scan(&b.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return b, candy.ErrConflict
	}
	return b, err
}

func (s *candyStore) SaveRule(ctx context.Context, rule candy.Rule) (candy.Rule, error) {
	if !rule.Settings.Valid() || !candy.ValidModel(rule.Target.Model) || rule.Target.AccountID <= 0 || rule.Target.Version != candy.Version {
		return rule, candy.ErrInvalid
	}
	target, err := json.Marshal(rule.Target)
	if err != nil {
		return rule, err
	}
	settings, err := json.Marshal(rule.Settings)
	if err != nil {
		return rule, err
	}
	args := []any{rule.Target.AccountID, rule.Target.Model, string(target), string(settings)}
	query := `INSERT INTO candy_rules (account_id,model,target,settings) VALUES ($1,$2,$3,$4)
 ON CONFLICT DO NOTHING RETURNING ` + candyFields
	if rule.ID != 0 || rule.Revision != 0 {
		query = `UPDATE candy_rules SET revision=revision+1,target=$3,settings=$4,state='{}',updated_at=now()
  WHERE account_id=$1 AND model=$2 AND id=$5 AND revision=$6 RETURNING ` + candyFields
		args = append(args, rule.ID, rule.Revision)
	}
	saved, err := scanCandyRule(s.db.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return saved, candy.ErrConflict
	}
	return saved, err
}

// Serialize each replay with edits on the same rule. An invalid or repeated
// sample aborts the entire batch, including any preceding state transitions.
func (s *candyStore) Record(ctx context.Context, expected candy.Rule, diagnostic bool, samples []candy.Sample) ([]candy.Result, error) {
	if len(samples) < 1 || len(samples) > 3 || (diagnostic && len(samples) != 1) {
		return nil, candy.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rule, err := scanCandyRule(tx.QueryRowContext(ctx, `SELECT `+candyFields+` FROM candy_rules WHERE id=$1 AND account_id=$2 FOR UPDATE`, expected.ID, expected.Target.AccountID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, candy.ErrConflict
	}
	if err != nil {
		return nil, err
	}
	if rule.Revision != expected.Revision || rule.Target != expected.Target || rule.Target.Version != candy.Version {
		return nil, candy.ErrConflict
	}
	var now time.Time
	if err = tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return nil, err
	}
	results := make([]candy.Result, 0, len(samples))
	for _, sample := range samples {
		result, err := rule.Apply(sample, diagnostic, now)
		if err != nil {
			return nil, err
		}
		body, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256([]byte(sample.Key))
		err = tx.QueryRowContext(ctx, `INSERT INTO candy_observations
  (rule_id,revision,sample_digest,observed_at,purpose,verdict,confirmed,result)
  VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (sample_digest) DO NOTHING RETURNING id`,
			rule.ID, rule.Revision, digest[:], result.At, result.Purpose, result.Verdict, result.Confirmed, string(body)).Scan(&result.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, candy.ErrDuplicate
		}
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	if !diagnostic {
		state, err := json.Marshal(rule.State)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE candy_rules SET state=$1 WHERE id=$2`, string(state), rule.ID); err != nil {
			return nil, err
		}
	}
	return results, tx.Commit()
}

func (s *candyStore) History(ctx context.Context, accountID, ruleID int64, days, page int) (candy.History, error) {
	history := candy.History{Items: []candy.Result{}}
	if (days != 1 && days != 7 && days != 30) || page < 1 || page > 100000 {
		return history, candy.ErrInvalid
	}
	const scope = ` FROM candy_observations o JOIN candy_rules r ON r.id=o.rule_id
 WHERE r.account_id=$1 AND o.rule_id=$2 AND o.observed_at >= now()-$3::integer*interval '24 hours'`
	const counts = `SELECT
 count(*) FILTER (WHERE purpose='routine' AND verdict='correct'),
 count(*) FILTER (WHERE purpose='routine' AND verdict='wrong'),
 count(*) FILTER (WHERE purpose='routine' AND verdict='unknown'),
 count(*) FILTER (WHERE purpose='routine' AND verdict='availability'),
 count(*) FILTER (WHERE confirmed),count(*) FILTER (WHERE purpose='diagnostic'),
 count(*) FILTER (WHERE purpose='confirmation')`
	c := &history.Counts
	err := s.db.QueryRowContext(ctx, counts+scope, accountID, ruleID, days).Scan(&c.Correct, &c.Wrong, &c.Unknown, &c.Availability, &c.Confirmed, &c.Diagnostics, &c.Followups)
	if err != nil {
		return history, err
	}
	const size = 20
	rows, err := s.db.QueryContext(ctx, `SELECT o.id,o.result`+scope+` ORDER BY o.observed_at DESC,o.id DESC LIMIT 21 OFFSET $4`, accountID, ruleID, days, (page-1)*size)
	if err != nil {
		return history, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(history.Items) == size {
			history.More = true
			break
		}
		var id int64
		var body []byte
		if err = rows.Scan(&id, &body); err != nil {
			return history, err
		}
		var item candy.Result
		if err = json.Unmarshal(body, &item); err != nil {
			return history, err
		}
		item.ID = id
		history.Items = append(history.Items, item)
	}
	return history, rows.Err()
}
