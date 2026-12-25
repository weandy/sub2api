package candy

import (
	"encoding/json"
	"time"
)

// Input excludes cache reads/writes. Output already includes reasoning tokens.
type ProbeUsage struct {
	Input      int    `json:"input"`
	Output     int    `json:"output"`
	CacheRead  int    `json:"cache_read"`
	CacheWrite int    `json:"cache_write"`
	Reasoning  int    `json:"reasoning"`
	Model      string `json:"model"`
	Tier       string `json:"tier"`
}

// Settle uses the price snapshot captured before dispatch. An unknown price
// returns zero and retains the full reserve as a conservative charge.
type ProbeQuote struct {
	Version string
	Reserve int64
	Settle  func(ProbeUsage) (int64, *int64)
}

func (cfg ProbeSettings) currency() string {
	if cfg.Identity == "" {
		return "CNY"
	}
	return "USD"
}

func (t *probeTx) checkQuote(p Preflight, account int64, cfg ProbeSettings, route ProbeRoute) (Preflight, error) {
	quote := route.Quote
	if quote == nil || quote.Reserve <= 0 || quote.Version == "" || quote.Settle == nil {
		p.Blocked = "price"
		return p, nil
	}
	p.Version, p.Reserve = quote.Version, quote.Reserve
	if p.Reserve > cfg.Limit {
		p.Blocked = "limit_exceeded"
		return p, nil
	}
	var cooling bool
	if err := t.row("SELECT EXISTS(SELECT 1 FROM candy_probe_attempts WHERE account_id=$1 AND cooldown_until>$2)", account, t.now).Scan(&cooling); err != nil {
		return p, err
	}
	if cooling {
		p.Blocked = "cooldown"
		return p, nil
	}
	data, err := json.Marshal([]any{"usd-v1", ProbeVersion, ProbePrompt, account, cfg.Group, cfg.Model, cfg.Protocol, cfg.Effort, cfg.Output, cfg.Identity,
		cfg.Binding, p.Route, p.Mapped, p.Issuer, p.subject, p.Version, p.Reserve})
	if err != nil {
		return p, err
	}
	p.Evidence = hash(string(data))
	return p, nil
}

// The attempt and day counters are finalized in the same transaction as
// the verdict. Missing usage, including a crash after intent, consumes the cap.
func (t *probeTx) settleUSD(d probeJob, reserved int64, current bool) error {
	status := "usage"
	charge := d.charge
	if charge <= 0 {
		status, charge, d.estimate = "conservative", reserved, nil
	} else if charge > reserved {
		status = "overrun"
	}
	var usage any
	if d.usage != nil {
		raw, err := json.Marshal(d.usage)
		if err != nil {
			return err
		}
		usage = string(raw)
	}
	var updated bool
	err := t.row(`WITH charged AS (
 UPDATE candy_probe_attempts SET actual=$2,account_micros=$3,cost_status=$4,usage=$5,settled_at=$6
 WHERE id=$1 AND currency='USD' AND actual IS NULL AND intent_at IS NOT NULL
 RETURNING day,reserved,purpose)
 UPDATE candy_probe_days d SET usd_settled=usd_settled+$2,usd_pending=usd_pending-c.reserved,
 usd_routine_settled=usd_routine_settled+CASE WHEN c.purpose='confirmation' THEN 0 ELSE $2 END,
 usd_routine_pending=usd_routine_pending-CASE WHEN c.purpose='confirmation' THEN 0 ELSE c.reserved END
 FROM charged c WHERE d.day=c.day RETURNING true`, d.ID, charge, d.estimate, status, usage, t.now).Scan(&updated)
	if err != nil || !current || status != "overrun" {
		return err
	}
	// A broken upper bound must not fund further diagnostics on this quote.
	if err = t.revoke(d.PlanID, "overrun"); err != nil {
		return err
	}
	return t.exec(`UPDATE candy_probe_plans SET enabled=false,evidence='',next_at=NULL,state='{}',
 revision=revision+1,blocked='overrun' WHERE id=$1 AND NOT archived`, d.PlanID)
}

// Count dispatched attempts on the same route, including crash settlement.
// Do not push a confirmation outside its window or erase a confirmed event.
func (t *probeTx) limitUnmetered(p *ProbePlan) error {
	missing := p.MissingStreak + 1
	if missing >= p.Settings.MissingLimit {
		if p.State.Event != 0 && p.State.Wrong < 3 {
			if err := t.exec("UPDATE candy_probe_events SET status='closed',reason='metering_pause' WHERE id=$1 AND status='open'", p.State.Event); err != nil {
				return err
			}
			p.State.Event = 0
		}
		if p.State.Wrong < 3 {
			p.State.First, p.State.Deadline, p.State.Wrong = nil, nil, 0
		}
		p.Next, p.State.Next, p.State.Regular = nil, nil, nil
		p.Settings.Enabled, p.Blocked = false, "metering_pause"
	} else if missing >= 2 && p.Next != nil && p.State.Next == nil {
		interval := time.Duration(p.Settings.IntervalMinutes) * time.Minute
		retry := t.now.Add(2*interval + jitterDelay(p.Settings.spread(interval)))
		if retry.After(*p.Next) {
			p.Next, p.State.Regular = &retry, &retry
		}
	}
	return nil
}
