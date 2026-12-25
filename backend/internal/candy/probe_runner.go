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

type probeJob struct {
	usage                           *ProbeUsage
	charge                          int64
	estimate                        *int64
	ID, PlanID                      int64
	Purpose, Correlation, Namespace string
	Sent, Expires                   time.Time
}

func (s *Probes) candidate(ctx context.Context) (ProbePlan, error) {
	return scanProbe(s.db.QueryRowContext(ctx, `SELECT `+probeFields+`
 FROM candy_probe_plans p CROSS JOIN candy_budget b
 LEFT JOIN candy_probe_attempts q ON q.plan_id=p.id AND q.completed_at IS NULL
 WHERE b.singleton AND b.probe_enabled AND b.probe_frozen='' AND NOT p.archived AND q.intent_at IS NULL
 AND ((q.id IS NOT NULL AND b.probe_manual) OR (p.enabled AND b.probe_auto AND p.next_at<=now()))
 AND NOT EXISTS(SELECT 1 FROM candy_probe_attempts a WHERE a.account_id=p.account_id AND a.intent_at IS NOT NULL AND a.completed_at IS NULL)
 ORDER BY CASE WHEN p.state ? 'next' THEN 0 WHEN q.id IS NOT NULL THEN 1 ELSE 2 END,
 coalesce(q.created_at,p.next_at),p.id LIMIT 1`))
}

func (s *Probes) claim(ctx context.Context, candidate ProbePlan, route ProbeRoute) (probeJob, error) {
	var job probeJob
	err := s.write(ctx, func(t *probeTx) error {
		if !t.policy.Enabled || t.policy.Frozen != "" {
			return nil
		}
		p, err := t.plan(candidate.ID)
		if err != nil {
			return err
		}
		if p.Archived || p.Revision != candidate.Revision || p.Evidence != candidate.Evidence {
			return nil
		}
		var active int
		var busy bool
		if err = t.row(`SELECT count(*),coalesce(bool_or(account_id=$1),false) FROM candy_probe_attempts WHERE intent_at IS NOT NULL AND completed_at IS NULL`, p.Account).Scan(&active, &busy); err != nil {
			return err
		}
		if busy || active >= t.policy.Concurrency {
			return nil
		}
		d := probeJob{PlanID: p.ID, Purpose: "diagnostic"}
		var valid bool
		err = t.row(`SELECT id,revision=$2 AND epoch=$3 AND evidence=$4 AND expires_at>$5 FROM candy_probe_attempts
 WHERE plan_id=$1 AND completed_at IS NULL AND intent_at IS NULL`, p.ID, p.Revision, t.policy.Epoch, p.Evidence, t.now).Scan(&d.ID, &valid)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			// A retired question or an invalidated diagnostic cannot keep a
			// past-due plan at the head of the scheduler queue.
			if p.Settings.Enabled && (!p.Calibrated || p.MeteringPaused) {
				return t.exec("UPDATE candy_probe_plans SET enabled=false,next_at=NULL,blocked='needsCalibration' WHERE id=$1", p.ID)
			}
			if !p.Settings.Enabled || !t.policy.Auto || p.Next == nil || p.Next.After(t.now) {
				return nil
			}
			d.Purpose = "routine"
			step := 1
			slot := fmt.Sprintf("regular/%d/%d/%d", p.ID, p.Revision, p.Next.UnixMicro())
			if p.State.Next != nil {
				d.Purpose = "confirmation"
				step = p.State.Wrong + 1
				slot = fmt.Sprintf("check/%d/%d", p.State.Event, step)
			}
			d.ID, err = t.enqueue(p, slot, d.Purpose, step, 0)
			if err != nil {
				return err
			}
		case err != nil:
			return err
		case !valid || !t.policy.Manual:
			return t.complete(p, d, ProbeResult{Verdict: "skipped", Reason: "expired"}, "")
		}
		pre, err := t.check(p.Account, p.Settings, route)
		if err != nil {
			return err
		}
		reason := pre.Blocked
		if p.Settings.Identity != "" && p.Settings.QuestionVersion != ProbeVersion {
			reason = "target_changed"
		}
		if reason == "" && route.Check != nil && !route.Check(t.ctx, t.Tx) {
			reason = "snapshot"
		}
		if err = t.clock(); err != nil {
			return err
		}
		if d.Purpose == "diagnostic" {
			if err = t.row("SELECT expires_at>$2 FROM candy_probe_attempts WHERE id=$1", d.ID, t.now).Scan(&valid); err != nil {
				return err
			}
			if !valid {
				reason = "expired"
			}
		}
		if reason == "" && p.Settings.Identity == "" {
			var backlog bool
			if err = t.row(`SELECT EXISTS(SELECT 1 FROM candy_probe_receipts b JOIN candy_probe_attempts a USING(correlation)
 WHERE b.disposition='' AND a.intent_at IS NOT NULL AND a.completed_at IS NOT NULL)`).Scan(&backlog); err != nil {
				return err
			}
			if backlog {
				return ErrConflict
			}
		}
		if reason == "" && (pre.Evidence != p.Evidence || route.Send == nil) {
			reason = "target_changed"
		}
		d.Expires = t.now.Add(time.Duration(p.Settings.Timeout) * time.Second)
		if d.Purpose == "confirmation" && p.State.Deadline.Before(d.Expires) {
			d.Expires = *p.State.Deadline
		}
		if !t.now.Before(d.Expires) {
			reason = "timing"
		}
		local := t.now.In(beijing)
		if local.Hour() == 23 && local.Minute() == 59 && local.Second() >= 55 {
			reason = "midnight"
		}
		if reason == "" {
			day := local.Format(time.DateOnly)
			if err = t.exec("INSERT INTO candy_probe_days(day) VALUES($1) ON CONFLICT DO NOTHING", day); err != nil {
				return err
			}
			ordinary := pre.Reserve
			if d.Purpose == "confirmation" {
				ordinary = 0
			}
			var ok bool
			reserveSQL := `UPDATE candy_probe_days SET pending=pending+$2,routine_pending=routine_pending+$3
 WHERE day=$1 AND settled+pending+$2<=$4 AND ($3::bigint=0 OR routine_settled+routine_pending+$3<=$5) RETURNING true`
			if p.Settings.Identity != "" {
				reserveSQL = `UPDATE candy_probe_days SET usd_pending=usd_pending+$2,usd_routine_pending=usd_routine_pending+$3
 WHERE day=$1 AND usd_settled+usd_pending+$2<=$4 AND ($3::bigint=0 OR usd_routine_settled+usd_routine_pending+$3<=$5) RETURNING true`
			}
			err = t.row(reserveSQL,
				day, pre.Reserve, ordinary, t.policy.DailyMicros, t.policy.RoutineMicros).Scan(&ok)
			if errors.Is(err, sql.ErrNoRows) {
				reason = "budget"
			} else if err != nil {
				return err
			}
		}
		if reason != "" {
			return t.complete(p, d, ProbeResult{Verdict: "skipped", Reason: reason}, "")
		}
		d.Namespace = pre.Issuer + "\x00" + pre.subject
		// This commit is the only dispatch permit. A crash never makes it claimable again.
		d.Sent = t.now
		err = t.row(`UPDATE candy_probe_attempts SET intent_at=$2,sent_at=$2,expires_at=$3,day=$4,reserved=$5,budget_revision=$6,
 issuer=$7,subject_ref=$8,price_version=$9,verdict='intent' WHERE id=$1 AND intent_at IS NULL AND completed_at IS NULL RETURNING correlation`,
			d.ID, t.now, d.Expires, local.Format(time.DateOnly), pre.Reserve, t.policy.Revision, pre.Issuer, pre.subject, pre.Version).Scan(&d.Correlation)
		if err == nil {
			job = d
		}
		return err
	})
	return job, err
}

func (s *Probes) finish(ctx context.Context, d probeJob, r ProbeResult, upstream string) error {
	return s.write(ctx, func(t *probeTx) error {
		var done bool
		if err := t.row("SELECT completed_at IS NOT NULL FROM candy_probe_attempts WHERE id=$1 AND plan_id=$2 AND intent_at IS NOT NULL", d.ID, d.PlanID).Scan(&done); err != nil || done {
			return err
		}
		p, err := t.plan(d.PlanID)
		if err != nil {
			return err
		}
		if t.now.After(d.Expires) {
			r = ProbeResult{Verdict: "availability", Reason: "timeout", ResponseID: r.ResponseID, RetrySeconds: r.RetrySeconds}
		}
		if upstream == "" && (p.Settings.Identity == "" || r.ResponseID == "") && (r.Verdict == "correct" || r.Verdict == "wrong") {
			r = ProbeResult{Verdict: "unknown", Reason: "unverified", ResponseID: r.ResponseID}
		}
		if upstream != "" {
			upstream = hash(d.Namespace + "\x00" + upstream)
			var replay bool
			if err = t.row("SELECT EXISTS(SELECT 1 FROM candy_probe_attempts WHERE upstream_hash=$1)", upstream).Scan(&replay); err != nil {
				return err
			}
			if replay {
				r = ProbeResult{Verdict: "unknown", Reason: "replay", ResponseID: r.ResponseID}
			}
		}
		return t.complete(p, d, r, upstream)
	})
}

func (t *probeTx) complete(p ProbePlan, d probeJob, r ProbeResult, upstream string) error {
	transportReason := r.Reason
	var cooldown *time.Time
	if r.Verdict == "availability" {
		until := t.now.Add(max(time.Duration(p.Settings.CooldownMinutes)*time.Minute, time.Duration(r.RetrySeconds)*time.Second))
		cooldown = &until
	}
	var digest *string
	var replay, event *int64
	var current bool
	var reserved int64
	var currency string
	if err := t.row(`SELECT revision=$2 AND epoch=$3,event_id,reserved,currency FROM candy_probe_attempts
 WHERE id=$1 AND completed_at IS NULL FOR UPDATE`, d.ID, p.Revision, t.policy.Epoch).Scan(&current, &event, &reserved, &currency); err != nil {
		return err
	}
	if r.ResponseID != "" {
		key := hash(d.Namespace + "\x00" + r.ResponseID)
		var prior int64
		err := t.row("SELECT id FROM candy_probe_attempts WHERE response_hash=$1", key).Scan(&prior)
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
		status := p.State.advance(p.Settings.Settings, d.Purpose, d.Sent, t.now, &r)
		if status == "open" && p.State.Event == 0 {
			if err := t.row(`INSERT INTO candy_probe_events(plan_id,revision,first_at,deadline,status)
    VALUES($1,$2,$3,$4,'open') RETURNING id`, p.ID, p.Revision, t.now, p.State.Deadline).Scan(&p.State.Event); err != nil {
				return err
			}
			id := p.State.Event
			event = &id
		}
		if status != "" && status != "open" && p.State.Event != 0 {
			if err := t.exec(`UPDATE candy_probe_events SET status=$2,reason=$3,
    confirmed_at=CASE WHEN $2='confirmed' THEN $4 ELSE confirmed_at END,
    passed_at=CASE WHEN $2='passed' THEN $4 ELSE passed_at END WHERE id=$1`, p.State.Event, status, r.Reason, t.now); err != nil {
				return err
			}
			if status != "confirmed" {
				p.State.Event = 0
			}
		}
		if d.Purpose != "diagnostic" {
			p.scheduleNext(d, t.now)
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
			p.Evidence = ""
			p.Settings.Enabled = false
			p.Blocked = r.Reason
		}
		if currency == "USD" && reserved > 0 && !d.Sent.IsZero() && d.charge <= 0 && p.Evidence != "" {
			if err := t.limitUnmetered(&p); err != nil {
				return err
			}
		}
		state, err := json.Marshal(p.State)
		if err != nil {
			return err
		}
		if err = t.exec(`UPDATE candy_probe_plans SET state=$2,next_at=$3,blocked=$4,enabled=$5,evidence=$6 WHERE id=$1`,
			p.ID, string(state), p.Next, p.Blocked, p.Settings.Enabled, p.Evidence); err != nil {
			return err
		}
	}
	if err := t.exec(`UPDATE candy_probe_attempts SET completed_at=$2,verdict=$3,reason=$4,answer=$5,
  response_hash=$6,replay_of=$7,event_id=$8,transport_reason=$9,cooldown_until=$10,upstream_hash=NULLIF($11,'') WHERE id=$1`, d.ID, t.now, r.Verdict, r.Reason, r.Answer, digest, replay, event, transportReason, cooldown, upstream); err != nil {
		return err
	}
	if currency == "USD" && reserved > 0 && !d.Sent.IsZero() {
		return t.settleUSD(d, reserved, current)
	}
	return nil
}

func (s *Probes) tick(ctx context.Context) error {
	p, err := s.candidate(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	prepare, release := context.WithTimeout(ctx, 5*time.Second)
	defer release()
	route := s.routes.Resolve(prepare, p.Account, p.Settings, true)
	if route.Release != nil {
		defer route.Release()
	}
	d, err := s.claim(prepare, p, route)
	if err != nil || d.ID == 0 {
		return err
	}
	probe, cancel := context.WithDeadline(ctx, d.Expires)
	defer cancel()
	if probe.Err() != nil || prepare.Err() != nil || time.Now().In(beijing).Format(time.DateOnly) != d.Sent.In(beijing).Format(time.DateOnly) {
		return s.cancelUnsent(ctx, d)
	}
	r, upstream := route.Send(probe, d.Correlation)
	if route.Quote != nil && r.Usage != nil {
		d.usage = r.Usage
		d.charge, d.estimate = route.Quote.Settle(*r.Usage)
	}
	for range 2 {
		if err = s.finish(ctx, d, r, upstream); err == nil || ctx.Err() != nil {
			break
		}
	}
	return err
}

// Only the holder of the committed permit can prove it never invoked Send.
func (s *Probes) cancelUnsent(ctx context.Context, d probeJob) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return s.write(cleanup, func(t *probeTx) error {
		p, err := t.plan(d.PlanID)
		if err != nil {
			return err
		}
		d.Sent = time.Time{}
		if err = t.complete(p, d, ProbeResult{Verdict: "skipped", Reason: "expired"}, ""); err != nil {
			return err
		}
		return t.exec(`WITH cancelled AS (
 UPDATE candy_probe_attempts SET actual=0,settled_at=$2,sent_at=NULL,cost_status='unsent' WHERE id=$1 AND actual IS NULL
 RETURNING day,reserved,purpose,currency)
 UPDATE candy_probe_days d SET pending=pending-CASE WHEN c.currency='CNY' THEN c.reserved ELSE 0 END,
 routine_pending=routine_pending-CASE WHEN c.currency='CNY' AND c.purpose<>'confirmation' THEN c.reserved ELSE 0 END,
 usd_pending=usd_pending-CASE WHEN c.currency='USD' THEN c.reserved ELSE 0 END,
 usd_routine_pending=usd_routine_pending-CASE WHEN c.currency='USD' AND c.purpose<>'confirmation' THEN c.reserved ELSE 0 END
 FROM cancelled c WHERE d.day=c.day`, d.ID, t.now)
	})
}

func (s *Probes) Start() func() {
	if s == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.runShadow(ctx)
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		workers := make(chan struct{}, 3)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := s.maintain(ctx); err != nil {
					if ctx.Err() == nil {
						log.Printf("candy reconciliation failed (%T)", err)
					}
					continue
				}
				select {
				case workers <- struct{}{}:
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer func() { <-workers }()
						if err := s.tick(ctx); err != nil && ctx.Err() == nil {
							log.Printf("candy observation failed (%T)", err)
						}
					}()
				default:
				}
			}
		}
	}()
	return func() { cancel(); wg.Wait() }
}
