package candy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
)

func (t *probeTx) revoke(id int64, reason string) error {
	if err := t.exec(`UPDATE candy_probe_events SET status='closed',reason=$2
 WHERE ($1::bigint=0 OR plan_id=$1) AND status IN ('open','confirmed')`, id, reason); err != nil {
		return err
	}
	return t.exec(`UPDATE candy_probe_attempts SET completed_at=$3,verdict='skipped',reason=$2
 WHERE ($1::bigint=0 OR plan_id=$1) AND completed_at IS NULL AND intent_at IS NULL`, id, reason, t.now)
}

func (t *probeTx) stop(reason string) error {
	if err := t.revoke(0, reason); err != nil {
		return err
	}
	return t.exec(`UPDATE candy_probe_plans SET revision=revision+1,enabled=false,next_at=NULL,state='{}',blocked=$1
 WHERE NOT archived`, reason)
}

func (s *Probes) SavePolicy(ctx context.Context, in Policy, stop bool) error {
	return s.write(ctx, func(t *probeTx) error {
		old := t.policy
		if stop && !old.Enabled {
			return nil
		}
		if in.Revision != old.Revision {
			return ErrConflict
		}
		if stop {
			in = old.Policy
			in.Enabled, in.Auto, in.Manual = false, false, false
		}
		if !in.Budget.Valid() || in.Concurrency < 1 || in.Concurrency > 3 || in.PendingHours < 1 || in.PendingHours > 168 ||
			(!in.Enabled && (in.Manual || in.Auto)) || (in.Enabled && old.Frozen != "") {
			return ErrInvalid
		}
		epoch := old.Epoch
		if old.Enabled && !in.Enabled || old.Auto && !in.Auto {
			epoch++
			if err := t.stop("stopped"); err != nil {
				return err
			}
		} else if old.Manual && !in.Manual {
			if err := t.exec(`UPDATE candy_probe_attempts SET completed_at=$1,verdict='skipped',reason='stopped'
 WHERE purpose='diagnostic' AND completed_at IS NULL AND intent_at IS NULL`, t.now); err != nil {
				return err
			}
		}
		return t.exec(`UPDATE candy_budget SET revision=revision+1,probe_usd_daily=$1,probe_usd_routine=$2,
 probe_enabled=$3,probe_auto=$4,probe_manual=$5,probe_concurrency=$6,probe_pending_hours=$7,probe_epoch=$8 WHERE singleton`,
			in.DailyMicros, in.RoutineMicros, in.Enabled, in.Auto, in.Manual, in.Concurrency, in.PendingHours, epoch)
	})
}

func (s *Probes) SavePlan(ctx context.Context, account, actor int64, in ProbeEdit) (ProbePlan, error) {
	var saved ProbePlan
	cfg := in.Settings
	stopping := in.Archive || in.Pause
	if account <= 0 || actor <= 0 || (in.ID == 0 && (in.Revision != 0 || stopping || cfg.Enabled)) || (!stopping && !cfg.valid()) {
		return saved, ErrInvalid
	}
	var route ProbeRoute
	if !stopping {
		if cfg.Identity != "" {
			cfg.QuestionVersion = ProbeVersion
			if cfg.MissingLimit == 0 {
				cfg.MissingLimit = defaultMissingLimit
			}
		}
		route = s.routes.Resolve(ctx, account, cfg, false)
	}
	err := s.write(ctx, func(t *probeTx) error {
		var old ProbePlan
		var err error
		if in.ID != 0 {
			old, err = t.plan(in.ID)
			if err != nil {
				return err
			}
			if old.Account != account || old.Revision != in.Revision || old.Archived {
				return ErrConflict
			}
			if err = t.revoke(in.ID, "revised"); err != nil {
				return err
			}
		}
		pre := Preflight{}
		var next *time.Time
		if stopping {
			cfg = old.Settings
			cfg.Enabled = false
			pre.Blocked = "paused"
		} else {
			pre, err = t.check(account, cfg, route)
			if err != nil {
				return err
			}
			if pre.Evidence != "" && pre.Evidence != in.Evidence {
				return ErrConflict
			}
			if cfg.Enabled {
				if !t.policy.Enabled || !t.policy.Auto || t.policy.Frozen != "" || pre.Blocked != "" ||
					!old.Calibrated || old.MeteringPaused || pre.Evidence != old.Evidence || cfg.Identity != "" && old.MissingStreak >= cfg.MissingLimit {
					return ErrConflict
				}
				at := cfg.firstProbe(t.now)
				next = &at
			}
		}
		var duplicate bool
		if err = t.row(`SELECT EXISTS(SELECT 1 FROM candy_probe_plans WHERE account_id=$1 AND NOT archived AND id<>$2
 AND settings->>'group'=$3 AND settings->>'model'=$4 AND settings->>'protocol'=$5 AND settings->>'effort'=$6)`,
			account, in.ID, fmt.Sprint(cfg.Group), cfg.Model, cfg.Protocol, cfg.Effort).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return ErrConflict
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		id := in.ID
		if id == 0 {
			err = t.row(`INSERT INTO candy_probe_plans(account_id,settings,evidence,actor_id,blocked)
 VALUES($1,$2,$3,$4,$5) RETURNING id`, account, string(raw), pre.Evidence, actor, pre.Blocked).Scan(&id)
		} else {
			err = t.exec(`UPDATE candy_probe_plans SET settings=$2,evidence=$3,actor_id=$4,blocked=$5,revision=revision+1,
 enabled=$6,next_at=$7,archived=$8,state='{}' WHERE id=$1`, id, string(raw), pre.Evidence, actor, pre.Blocked, cfg.Enabled, next, in.Archive)
		}
		if err != nil {
			return err
		}
		saved, err = t.plan(id)
		return err
	})
	return saved, err
}

func (t *probeTx) enqueue(p ProbePlan, slot, purpose string, step int, actor int64) (int64, error) {
	var id int64
	err := t.row(`INSERT INTO candy_probe_attempts(plan_id,revision,account_id,settings,evidence,epoch,slot,purpose,step,actor_id,created_at,expires_at,event_id,correlation,currency)
 SELECT id,revision,account_id,settings,evidence,$2,$3,$4,$5,NULLIF($6::bigint,0),$7,$8,NULLIF($9::bigint,0),$10,
 CASE WHEN settings->>'identity' IN ('account','dedicated') THEN 'USD' ELSE 'CNY' END
 FROM candy_probe_plans WHERE id=$1 ON CONFLICT DO NOTHING RETURNING id`,
		p.ID, t.policy.Epoch, slot, purpose, step, actor, t.now, t.now.Add(time.Minute), p.State.Event, uuid.NewString()).Scan(&id)
	return id, err
}

func (s *Probes) Diagnose(ctx context.Context, account, actor int64, d Diagnostic) (int64, error) {
	if account <= 0 || actor <= 0 || !identifier.MatchString(d.Key) || d.ID <= 0 || d.Evidence == "" {
		return 0, ErrInvalid
	}
	var id int64
	err := s.write(ctx, func(t *probeTx) error {
		slot := fmt.Sprintf("manual/%d/%s", actor, hash(d.Key))
		var match bool
		err := t.row(`SELECT id,account_id=$2 AND plan_id=$3 AND revision=$4 AND evidence=$5
 FROM candy_probe_attempts WHERE slot=$1`, slot, account, d.ID, d.Revision, d.Evidence).Scan(&id, &match)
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
		if !t.policy.Enabled || !t.policy.Manual || t.policy.Frozen != "" || p.Account != account || p.Archived ||
			p.Revision != d.Revision || p.Evidence != d.Evidence || p.State.Next != nil || slices.Contains([]string{"auth", "mismatch", "target_changed", "stopped", "paused"}, p.Blocked) {
			return ErrConflict
		}
		var pending bool
		if err = t.row(`SELECT EXISTS(SELECT 1 FROM candy_probe_attempts WHERE account_id=$1 AND purpose='diagnostic'
 AND (completed_at IS NULL OR (currency=$2 AND intent_at IS NOT NULL AND actual IS NULL)))`, account, p.Settings.currency()).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return ErrConflict
		}
		id, err = t.enqueue(p, slot, "diagnostic", 0, actor)
		return err
	})
	return id, err
}

func (s *Probes) Review(ctx context.Context, account, actor int64, r Review) error {
	if actor <= 0 || !slices.Contains([]string{"pending", "supported", "false_positive", "insufficient"}, r.Label) {
		return ErrInvalid
	}
	var id int64
	err := s.db.QueryRowContext(ctx, `UPDATE candy_probe_events e SET review_actor=$1,reviewed_at=clock_timestamp(),label=$2,
 review_version=review_version+1 FROM candy_probe_plans p WHERE e.id=$3 AND e.review_version=$4 AND p.id=e.plan_id AND p.account_id=$5 RETURNING e.id`, actor, r.Label, r.ID, r.Version, account).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	return err
}
