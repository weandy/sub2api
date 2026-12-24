package candy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

// Claim and intent are one transaction. There is no separately leased, resendable job.
func (s *Simulator) claim(ctx context.Context) (*Dispatch, error) {
	var job *Dispatch
	err := s.write(ctx, func(t *simTx) error {
		if !t.policy.Enabled || t.policy.Frozen != "" {
			return nil
		}
		var active int
		if err := t.row(`SELECT count(*) FROM candy_sim_attempts WHERE intent_at IS NOT NULL AND completed_at IS NULL`).Scan(&active); err != nil {
			return err
		}
		if active >= t.policy.Concurrency {
			return nil
		}
		var pid, id int64
		err := t.row(`SELECT p.id,coalesce(a.id,0) FROM candy_sim_plans p
   LEFT JOIN candy_sim_attempts a ON a.plan_id=p.id AND a.completed_at IS NULL
   WHERE NOT p.archived AND a.intent_at IS NULL
   AND ((a.id IS NOT NULL AND $1) OR (p.enabled AND $2 AND p.next_at<=$3))
   AND NOT EXISTS (SELECT 1 FROM candy_sim_attempts w WHERE w.fixture=p.fixture AND w.intent_at IS NOT NULL AND w.completed_at IS NULL)
   ORDER BY CASE WHEN p.state ? 'next' THEN 0 WHEN a.id IS NOT NULL THEN 1 ELSE 2 END,
    coalesce(a.created_at,p.next_at),p.id LIMIT 1 FOR UPDATE OF p SKIP LOCKED`, t.policy.Manual, t.policy.Auto, t.now).Scan(&pid, &id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		p, err := t.plan(pid)
		if err != nil {
			return err
		}
		purpose, step := "diagnostic", 0
		if id == 0 {
			purpose, step = "routine", 1
			slot := fmt.Sprintf("regular/%d/%d/%d", pid, p.Revision, p.Next.UnixMicro())
			if p.State.Next != nil {
				purpose, step = "confirmation", p.State.Wrong+1
				slot = fmt.Sprintf("check/%d/%d", p.State.Event, step)
			}
			id, err = t.enqueue(p, slot, purpose, step, 0)
			if err != nil {
				return err
			}
		}
		if err = t.clock(); err != nil {
			return err
		}
		dispatch := Dispatch{ID: id, Purpose: purpose, Settings: p.Settings, Step: step, Confirmed: p.State.Wrong == 3}
		reason, err := t.authorize(p, &dispatch)
		if err != nil {
			return err
		}
		if reason != "" {
			return t.complete(p, dispatch, ProbeResult{Verdict: "skipped", Reason: reason})
		}
		job = &dispatch
		return nil
	})
	if err != nil {
		return nil, err
	}
	return job, nil
}

func (t *simTx) authorize(p Plan, d *Dispatch) (string, error) {
	cfg := p.Settings
	pre, err := cfg.Preview()
	if err != nil || pre.Evidence != p.Evidence {
		return "target_changed", nil
	}
	if pre.Blocked != "" {
		return pre.Blocked, nil
	}
	if p.State.Cooldown != nil && t.now.Before(*p.State.Cooldown) {
		return "cooldown", nil
	}
	var cooldown *time.Time
	if err = t.row("SELECT max(cooldown_until) FROM candy_sim_attempts WHERE fixture=$1 AND cooldown_until>$2", cfg.Fixture, t.now).Scan(&cooldown); err != nil {
		return "", err
	}
	if cooldown != nil {
		return "cooldown", nil
	}
	var valid, overdue bool
	err = t.row(`SELECT revision=$2 AND epoch=$3 AND evidence=$4 AND expires_at>$5,
 EXISTS(SELECT 1 FROM candy_sim_attempts b WHERE b.fixture=$6 AND b.actual IS NULL AND b.intent_at<$7)
 FROM candy_sim_attempts WHERE id=$1 AND intent_at IS NULL AND completed_at IS NULL`,
		d.ID, p.Revision, t.policy.Epoch, p.Evidence, t.now, cfg.Fixture, t.now.Add(-time.Duration(t.policy.PendingHours)*time.Hour)).Scan(&valid, &overdue)
	if err != nil {
		return "", err
	}
	if !valid {
		return "expired", nil
	}
	if overdue {
		return "overdue", nil
	}
	d.Expires = t.now.Add(time.Duration(cfg.Timeout) * time.Second)
	if d.Purpose == "confirmation" {
		if t.now.Before(*p.State.Next) || !t.now.Before(*p.State.Deadline) {
			return "timing", nil
		}
		if p.State.Deadline.Before(d.Expires) {
			d.Expires = *p.State.Deadline
		}
	}
	local := t.now.In(beijing)
	if local.Hour() == 23 && local.Minute() == 59 && local.Second() >= 58 {
		return "midnight", nil
	}
	day := local.Format(time.DateOnly)
	if err = t.exec(`INSERT INTO candy_sim_days(day) VALUES($1) ON CONFLICT DO NOTHING`, day); err != nil {
		return "", err
	}
	ordinary := int64(0)
	if d.Purpose != "confirmation" {
		ordinary = pre.Reserve
	}
	var ok bool
	err = t.row(`UPDATE candy_sim_days SET pending=pending+$2,routine_pending=routine_pending+$3
 WHERE day=$1 AND settled+pending+$2<=$4 AND ($3::bigint=0 OR routine_settled+routine_pending+$3<=$5)
 RETURNING true`, day, pre.Reserve, ordinary, t.policy.DailyMicros, t.policy.RoutineMicros).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return "budget", nil
	}
	if err != nil {
		return "", err
	}
	return "", t.row(`UPDATE candy_sim_attempts SET intent_at=$2,expires_at=$3,day=$4,reserved=$5,budget_revision=$6,verdict='intent'
 WHERE id=$1 AND intent_at IS NULL AND completed_at IS NULL RETURNING true`, d.ID, t.now, d.Expires, day, pre.Reserve, t.policy.Revision).Scan(&ok)
}

// Pin the dispatch timestamp after the intent commits. Recheck the epoch, window
// and billing day. A failed acknowledgement is never retried.
func (s *Simulator) markSent(ctx context.Context, d *Dispatch) error {
	return s.write(ctx, func(t *simTx) error {
		var planID int64
		var day string
		var current bool
		err := t.row(`SELECT a.plan_id,a.day::text,a.revision=p.revision AND a.epoch=$2
   FROM candy_sim_attempts a JOIN candy_sim_plans p ON p.id=a.plan_id
   WHERE a.id=$1 AND a.intent_at IS NOT NULL AND a.sent_at IS NULL AND a.completed_at IS NULL`, d.ID, t.policy.Epoch).Scan(&planID, &day, &current)
		if err != nil {
			return err
		}
		if !current || !t.policy.Enabled || t.policy.Frozen != "" || (d.Purpose == "diagnostic" && !t.policy.Manual) ||
			!t.now.Before(d.Expires) || t.now.In(beijing).Format(time.DateOnly) != day {
			p, err := t.plan(planID)
			if err != nil {
				return err
			}
			if err = t.complete(p, *d, ProbeResult{Verdict: "skipped", Reason: "cancelled"}); err != nil {
				return err
			}
			return t.settle(d.ID, 0)
		}
		d.Sent = t.now
		return t.exec("UPDATE candy_sim_attempts SET sent_at=$2 WHERE id=$1", d.ID, t.now)
	})
}

func (s *Simulator) finish(ctx context.Context, d Dispatch, r ProbeResult) error {
	return s.write(ctx, func(t *simTx) error {
		var pid int64
		var done bool
		if err := t.row(`SELECT plan_id,completed_at IS NOT NULL FROM candy_sim_attempts WHERE id=$1 AND intent_at IS NOT NULL`, d.ID).Scan(&pid, &done); err != nil || done {
			return err
		}
		p, err := t.plan(pid)
		if err != nil {
			return err
		}
		if t.now.After(d.Expires) {
			r = ProbeResult{Verdict: "availability", Reason: "timeout"}
		}
		return t.complete(p, d, r)
	})
}

func (t *simTx) complete(p Plan, d Dispatch, r ProbeResult) error {
	transportReason := r.Reason
	var cooldown *time.Time
	if r.Verdict == "availability" {
		until := t.now.Add(max(time.Duration(d.Settings.CooldownMinutes)*time.Minute, time.Duration(r.RetrySeconds)*time.Second))
		cooldown = &until
	}
	var digest *string
	var replay, event *int64
	var current bool
	if err := t.row(`SELECT revision=$2 AND epoch=$3,event_id FROM candy_sim_attempts
 WHERE id=$1 AND completed_at IS NULL FOR UPDATE`, d.ID, p.Revision, t.policy.Epoch).Scan(&current, &event); err != nil {
		return err
	}
	if r.ResponseID != "" {
		key := hash(d.Settings.Fixture + "/" + r.ResponseID)
		var prior int64
		err := t.row("SELECT id FROM candy_sim_attempts WHERE response_hash=$1", key).Scan(&prior)
		switch {
		case err == nil:
			replay = &prior
			r = ProbeResult{Verdict: "unknown", Reason: "replay"}
		case errors.Is(err, sql.ErrNoRows):
			digest = &key
		default:
			return err
		}
	}
	if !current {
		r = ProbeResult{Verdict: "unknown", Reason: "stale"}
	} else {
		status := p.advance(d.Purpose, d.Sent, t.now, &r)
		if status == "open" && p.State.Event == 0 {
			if err := t.row(`INSERT INTO candy_sim_events(plan_id,revision,first_at,deadline,status)
    VALUES($1,$2,$3,$4,'open') RETURNING id`, p.ID, p.Revision, t.now, p.State.Deadline).Scan(&p.State.Event); err != nil {
				return err
			}
			id := p.State.Event
			event = &id
		}
		if status != "" && status != "open" && p.State.Event != 0 {
			if err := t.exec(`UPDATE candy_sim_events SET status=$2,reason=$3,
    confirmed_at=CASE WHEN $2='confirmed' THEN $4 ELSE confirmed_at END,
    passed_at=CASE WHEN $2='passed' THEN $4 ELSE passed_at END WHERE id=$1`, p.State.Event, status, r.Reason, t.now); err != nil {
				return err
			}
			if status != "confirmed" {
				p.State.Event = 0
			}
		}
		if d.Purpose != "diagnostic" {
			origin := p.State.Regular
			if origin == nil {
				origin = p.Next
			}
			next := p.Settings.nextSlot(*origin, t.now)
			p.State.Regular = &next
			p.Next = &next
			if p.State.Next != nil {
				p.Next = p.State.Next
			}
		}
		if p.Next != nil && p.State.Cooldown != nil && p.State.Cooldown.After(*p.Next) {
			p.Next = p.State.Cooldown
		}
		p.Blocked = ""
		if r.Verdict == "skipped" || r.Verdict == "availability" {
			p.Blocked = r.Reason
		}
		if r.Reason == "auth" || r.Reason == "target_changed" || r.Reason == "mismatch" {
			p.Next = nil
			p.Settings.Enabled = false
			p.Blocked = r.Reason
		}
		state, err := json.Marshal(p.State)
		if err != nil {
			return err
		}
		if err = t.exec(`UPDATE candy_sim_plans SET state=$2,next_at=$3,blocked=$4,enabled=$5 WHERE id=$1`,
			p.ID, string(state), p.Next, p.Blocked, p.Settings.Enabled); err != nil {
			return err
		}
	}
	return t.exec(`UPDATE candy_sim_attempts SET completed_at=$2,verdict=$3,reason=$4,answer=$5,
  response_hash=$6,replay_of=$7,event_id=$8,transport_reason=$9,cooldown_until=$10 WHERE id=$1`, d.ID, t.now, r.Verdict, r.Reason, r.Answer, digest, replay, event, transportReason, cooldown)
}

// Only this in-process bill source can settle simulated charges. Request IDs
// are immutable, so repeats and late bills always hit the original Beijing day.
func (t *simTx) settle(id, amount int64) error {
	var reserved int64
	var actual *int64
	var day, purpose, fixture string
	err := t.row(`SELECT reserved,actual,day::text,purpose,fixture FROM candy_sim_attempts
 WHERE id=$1 AND completed_at IS NOT NULL AND intent_at IS NOT NULL FOR UPDATE`, id).Scan(&reserved, &actual, &day, &purpose, &fixture)
	if err != nil {
		return err
	}
	if amount < 0 {
		return ErrInvalid
	}
	if actual != nil {
		if *actual == amount {
			return nil
		}
		return t.freeze("bill_conflict")
	}
	var routine, held int64
	if purpose != "confirmation" {
		routine, held = amount, reserved
	}
	if err = t.exec(`UPDATE candy_sim_days SET settled=settled+$2,pending=pending-$3,routine_settled=routine_settled+$4,
   routine_pending=routine_pending-$5 WHERE day=$1`, day, amount, reserved, routine, held); err != nil {
		return err
	}
	if err = t.exec(`UPDATE candy_sim_attempts SET actual=$2,settled_at=$3,bill_hash=$4 WHERE id=$1`,
		id, amount, t.now, hash(fmt.Sprintf("CNY/sim/%s/%d", fixture, id))); err != nil {
		return err
	}
	if amount > reserved {
		return t.freeze("overrun")
	}
	return nil
}

func (t *simTx) freeze(reason string) error {
	if err := t.revoke(0, reason); err != nil {
		return err
	}
	if err := t.exec(`UPDATE candy_sim_plans SET enabled=false,next_at=NULL,state='{}',blocked=$1,revision=revision+1 WHERE NOT archived`, reason); err != nil {
		return err
	}
	return t.exec(`UPDATE candy_budget SET sim_frozen=$1,sim_enabled=false,sim_auto=false,sim_manual=false,
  revision=revision+1,sim_epoch=sim_epoch+1 WHERE singleton`, reason)
}

// Maintenance remains active when scheduling is stopped. Unknown delivery keeps
// its reservation until there is an independent simulated bill.
func (s *Simulator) maintain(ctx context.Context) error {
	return s.write(ctx, func(t *simTx) error {
		var d Dispatch
		var pid int64
		err := t.row(`SELECT id,plan_id,purpose,coalesce(sent_at,intent_at) FROM candy_sim_attempts
   WHERE intent_at IS NOT NULL AND completed_at IS NULL AND expires_at<$1 ORDER BY id LIMIT 1`, t.now).Scan(&d.ID, &pid, &d.Purpose, &d.Sent)
		if err == nil {
			p, err := t.plan(pid)
			if err != nil {
				return err
			}
			d.Settings = p.Settings
			return t.complete(p, d, ProbeResult{Verdict: "unknown", Reason: "dispatch_uncertain"})
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var id, amount int64
		err = t.row(`SELECT id,CASE settings->>'scenario' WHEN 'overrun' THEN reserved+1 WHEN 'free' THEN 0
     ELSE LEAST(reserved,30000) END FROM candy_sim_attempts
   WHERE completed_at IS NOT NULL AND sent_at IS NOT NULL AND actual IS NULL AND transport_reason NOT IN ('dispatch_uncertain','timeout')
   AND (settings->>'scenario'<>'late_bill' OR completed_at<=$1::timestamptz-interval '60 seconds')
   ORDER BY id LIMIT 1`, t.now).Scan(&id, &amount)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return t.settle(id, amount)
	})
}

func (s *Simulator) tick(ctx context.Context) error {
	if err := s.maintain(ctx); err != nil {
		return err
	}
	d, err := s.claim(ctx)
	if err != nil || d == nil {
		return err
	}
	if err = s.markSent(ctx, d); err != nil || d.Sent.IsZero() {
		return err
	}
	probe, cancel := context.WithTimeout(ctx, d.Expires.Sub(d.Sent))
	defer cancel()
	result := d.execute(probe)
	if err = s.finish(ctx, *d, result); err != nil {
		return err
	}
	return s.maintain(ctx)
}

func (s *Simulator) Start() func() {
	if s == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := s.tick(ctx); err != nil && ctx.Err() == nil {
					log.Printf("candy simulation tick failed (%T)", err)
				}
			}
		}
	}()
	return func() { cancel(); wg.Wait() }
}
