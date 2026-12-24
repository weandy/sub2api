package candy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

type simTx struct{ *budgetTx }

type budgetTx struct {
	*sql.Tx
	ctx    context.Context
	policy SimPolicy
	now    time.Time
}

const policyQuery = `SELECT revision,daily_micros,routine_micros,sim_enabled,sim_auto,sim_manual,
 sim_concurrency,sim_pending_hours,sim_epoch,sim_frozen FROM candy_budget WHERE singleton`

func readPolicy(row *sql.Row, p *SimPolicy) error {
	return row.Scan(&p.Revision, &p.DailyMicros, &p.RoutineMicros, &p.Enabled, &p.Auto, &p.Manual, &p.Concurrency, &p.PendingHours, &p.Epoch, &p.Frozen)
}

// All simulation writers serialize on the same policy row. No lock spans a probe.
func (s *Simulator) write(ctx context.Context, fn func(*simTx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t := &simTx{&budgetTx{Tx: tx, ctx: ctx}}
	if err = readPolicy(t.row(policyQuery+" FOR UPDATE"), &t.policy); err != nil {
		return err
	}
	if err = t.clock(); err != nil {
		return err
	}
	if err = fn(t); errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	} else if err != nil {
		return err
	}
	return tx.Commit()
}

func (t *budgetTx) clock() error                       { return t.row("SELECT clock_timestamp()").Scan(&t.now) }
func (t *budgetTx) row(q string, args ...any) *sql.Row { return t.QueryRowContext(t.ctx, q, args...) }
func (t *budgetTx) exec(q string, args ...any) error {
	_, err := t.ExecContext(t.ctx, q, args...)
	return err
}

const planFields = `id,revision,settings,evidence,state,next_at,blocked,archived,enabled`

func scanPlan(row interface{ Scan(...any) error }) (Plan, error) {
	var p Plan
	var config, state []byte
	var enabled bool
	if err := row.Scan(&p.ID, &p.Revision, &config, &p.Evidence, &state, &p.Next, &p.Blocked, &p.Archived, &enabled); err != nil {
		return p, err
	}
	if err := json.Unmarshal(config, &p.Settings); err != nil {
		return p, err
	}
	p.Settings.Enabled = enabled
	return p, json.Unmarshal(state, &p.State)
}
func (t *simTx) plan(id int64) (Plan, error) {
	return scanPlan(t.row("SELECT "+planFields+" FROM candy_sim_plans WHERE id=$1 FOR UPDATE", id))
}

func (t *simTx) revoke(id int64, reason string) error {
	if err := t.exec(`UPDATE candy_sim_events SET status='closed',reason=$2
 WHERE ($1::bigint=0 OR plan_id=$1) AND status IN ('open','confirmed')`, id, reason); err != nil {
		return err
	}
	return t.exec(`UPDATE candy_sim_attempts SET completed_at=$3,verdict='skipped',reason=$2
 WHERE ($1::bigint=0 OR plan_id=$1) AND completed_at IS NULL AND intent_at IS NULL`, id, reason, t.now)
}

func (s *Simulator) SavePolicy(ctx context.Context, in Policy, stop bool) error {
	return s.write(ctx, func(t *simTx) error {
		old := t.policy
		if stop && !old.Enabled && !old.Auto && !old.Manual {
			return nil
		}
		if old.Revision != in.Revision {
			return ErrConflict
		}
		if stop {
			in = old.Policy
			in.Enabled, in.Auto, in.Manual = false, false, false
		}
		if !in.Budget.Valid() || in.Concurrency < 1 || in.Concurrency > 3 || in.PendingHours < 1 || in.PendingHours > 168 ||
			(!in.Enabled && (in.Auto || in.Manual)) || (in.Enabled && old.Frozen != "") {
			return ErrInvalid
		}
		epoch := old.Epoch
		if stop || (old.Enabled && !in.Enabled) || (old.Auto && !in.Auto) {
			epoch++
			if err := t.revoke(0, "stopped"); err != nil {
				return err
			}
			if err := t.exec(`UPDATE candy_sim_plans SET revision=revision+1,enabled=false,state='{}',next_at=NULL,blocked='stopped' WHERE NOT archived`); err != nil {
				return err
			}
		} else if old.Manual && !in.Manual {
			// Cancel unsent diagnostic intents while holding the same lock as markSent.
			if err := t.exec(`WITH cancelled AS (
     UPDATE candy_sim_attempts SET completed_at=$1,actual=0,settled_at=$1,verdict='skipped',reason='stopped'
     WHERE purpose='diagnostic' AND intent_at IS NOT NULL AND sent_at IS NULL AND completed_at IS NULL
     RETURNING day,reserved
   ), held AS (SELECT day,sum(reserved) AS amount FROM cancelled GROUP BY day)
   UPDATE candy_sim_days d SET pending=d.pending-held.amount,routine_pending=d.routine_pending-held.amount
   FROM held WHERE d.day=held.day`, t.now); err != nil {
				return err
			}
			if err := t.exec(`UPDATE candy_sim_attempts SET completed_at=$1,verdict='skipped',reason='stopped'
   WHERE purpose='diagnostic' AND completed_at IS NULL AND intent_at IS NULL`, t.now); err != nil {
				return err
			}
		}
		return t.row(`UPDATE candy_budget SET revision=revision+1,daily_micros=$1,routine_micros=$2,
  sim_enabled=$3,sim_auto=$4,sim_manual=$5,sim_concurrency=$6,sim_pending_hours=$7,sim_epoch=$8 WHERE singleton
  AND (NOT probe_enabled OR (daily_micros >= $1 AND routine_micros >= $2)) RETURNING revision`,
			in.DailyMicros, in.RoutineMicros, in.Enabled, in.Auto, in.Manual, in.Concurrency, in.PendingHours, epoch).Scan(&in.Revision)
	})
}

func (s *Simulator) SavePlan(ctx context.Context, actor int64, in EditPlan) (Plan, error) {
	var saved Plan
	err := s.write(ctx, func(t *simTx) error {
		cfg := in.Settings
		if in.ID == 0 && (in.Revision != 0 || in.Archive || cfg.Enabled) {
			return ErrInvalid
		}
		if in.ID != 0 {
			old, err := t.plan(in.ID)
			if err != nil {
				return err
			}
			if old.Revision != in.Revision || old.Archived {
				return ErrConflict
			}
			if in.Archive {
				cfg = old.Settings
				cfg.Enabled = false
			}
			if err = t.revoke(in.ID, "revised"); err != nil {
				return err
			}
		}
		pre, err := cfg.Preview()
		if err != nil {
			return err
		}
		var next *time.Time
		if cfg.Enabled {
			if !t.policy.Enabled || !t.policy.Auto || t.policy.Frozen != "" || pre.Blocked != "" {
				return ErrConflict
			}
			at := t.now.Add(time.Duration(cfg.Offset) * time.Minute)
			next = &at
		}
		var duplicate bool
		if err = t.row(`SELECT EXISTS(SELECT 1 FROM candy_sim_plans WHERE NOT archived AND id<>$1
    AND fixture=$2 AND settings->>'group'=$3 AND settings->>'model'=$4 AND settings->>'protocol'=$5 AND settings->>'effort'=$6)`,
			in.ID, cfg.Fixture, cfg.Group, cfg.Model, cfg.Protocol, cfg.Effort).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return ErrConflict
		}
		data, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		args := []any{cfg.Fixture, string(data), pre.Evidence, actor, pre.Blocked}
		q := `INSERT INTO candy_sim_plans(fixture,settings,evidence,actor_id,blocked) VALUES($1,$2,$3,$4,$5)`
		if in.ID != 0 {
			q = `UPDATE candy_sim_plans SET fixture=$1,settings=$2,evidence=$3,actor_id=$4,blocked=$5,revision=revision+1,
      state='{}',enabled=$6,next_at=$7,archived=$8 WHERE id=$9`
			args = append(args, cfg.Enabled, next, in.Archive, in.ID)
		}
		saved, err = scanPlan(t.row(q+" RETURNING "+planFields, args...))
		return err
	})
	return saved, err
}

type Diagnostic struct {
	ID       int64  `json:"id"`
	Revision int64  `json:"revision"`
	Evidence string `json:"evidence"`
	Key      string `json:"key"`
}

func (s *Simulator) Diagnose(ctx context.Context, actor int64, d Diagnostic) (int64, error) {
	if !identifier.MatchString(d.Key) || d.ID <= 0 {
		return 0, ErrInvalid
	}
	var id int64
	err := s.write(ctx, func(t *simTx) error {
		slot := fmt.Sprintf("manual/%d/%s", actor, hash(d.Key))
		var match bool
		err := t.row(`SELECT id,plan_id=$2 AND revision=$3 AND evidence=$4 FROM candy_sim_attempts WHERE slot=$1`, slot, d.ID, d.Revision, d.Evidence).Scan(&id, &match)
		if err == nil {
			if !match {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		p, err := t.plan(d.ID)
		if err != nil {
			return err
		}
		pre, err := p.Settings.Preview()
		if err != nil {
			return err
		}
		if !t.policy.Enabled || !t.policy.Manual || t.policy.Frozen != "" || p.Archived || p.Revision != d.Revision || p.Evidence != d.Evidence ||
			pre.Evidence != p.Evidence || pre.Blocked != "" || slices.Contains([]string{"auth", "mismatch", "target_changed"}, p.Blocked) || p.State.Next != nil ||
			(p.State.Cooldown != nil && p.State.Cooldown.After(t.now)) {
			return ErrConflict
		}
		id, err = t.enqueue(p, slot, "diagnostic", 0, actor)
		return err
	})
	return id, err
}

func (t *simTx) enqueue(p Plan, slot, purpose string, step int, actor int64) (int64, error) {
	var id int64
	err := t.row(`INSERT INTO candy_sim_attempts(plan_id,revision,fixture,settings,evidence,epoch,slot,purpose,step,actor_id,created_at,expires_at,event_id)
 SELECT id,revision,fixture,settings,evidence,$2,$3,$4,$5,NULLIF($6::bigint,0),$7,$8,NULLIF($9::bigint,0)
 FROM candy_sim_plans WHERE id=$1 ON CONFLICT DO NOTHING RETURNING id`,
		p.ID, t.policy.Epoch, slot, purpose, step, actor, t.now, t.now.Add(time.Minute), p.State.Event).Scan(&id)
	return id, err
}

// Acknowledging a simulated billing fault only clears the latch. All plans stay stopped.
func (s *Simulator) Acknowledge(ctx context.Context, revision int64) error {
	return s.write(ctx, func(t *simTx) error {
		if t.policy.Revision != revision || t.policy.Enabled || t.policy.Frozen == "" {
			return ErrConflict
		}
		return t.exec("UPDATE candy_budget SET sim_frozen='',revision=revision+1 WHERE singleton")
	})
}

// The operator can trigger delivery of a missing synthetic receipt, never its amount.
func (s *Simulator) DeliverReceipt(ctx context.Context, id int64) error {
	return s.write(ctx, func(t *simTx) error {
		var amount int64
		err := t.row(`SELECT CASE WHEN sent_at IS NULL OR settings->>'scenario'='free' THEN 0 ELSE LEAST(reserved,30000) END
   FROM candy_sim_attempts WHERE id=$1 AND completed_at IS NOT NULL AND intent_at IS NOT NULL
   AND transport_reason IN ('dispatch_uncertain','timeout') FOR UPDATE`, id).Scan(&amount)
		if err != nil {
			return err
		}
		return t.settle(id, amount)
	})
}

type Review struct {
	ID      int64  `json:"id"`
	Version int64  `json:"version"`
	Label   string `json:"label"`
}

func (s *Simulator) Review(ctx context.Context, actor int64, r Review) error {
	if !slices.Contains([]string{"pending", "supported", "false_positive", "insufficient"}, r.Label) {
		return ErrInvalid
	}
	var id int64
	err := s.db.QueryRowContext(ctx, `UPDATE candy_sim_events SET review_actor=$1,reviewed_at=clock_timestamp(),label=$2,
 review_version=review_version+1 WHERE id=$3 AND review_version=$4 RETURNING id`, actor, r.Label, r.ID, r.Version).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	return err
}
