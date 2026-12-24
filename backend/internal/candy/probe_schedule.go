package candy

import (
	"math/rand/v2"
	"time"
)

func jitterDelay(span time.Duration) time.Duration {
	if span <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(span/time.Microsecond)+1)) * time.Microsecond
}

func (s ProbeSettings) spread(interval time.Duration) time.Duration {
	return interval * time.Duration(s.JitterPercent) / 100
}

func (s ProbeSettings) firstProbe(now time.Time) time.Time {
	delay := jitterDelay(s.spread(time.Duration(s.IntervalMinutes) * time.Minute))
	return now.Add(time.Duration(s.Offset)*time.Minute + delay)
}

// Draw once inside the completion transaction. A confirmation keeps the
// previously drawn routine time unless that slot has already elapsed.
func (p *ProbePlan) scheduleNext(job probeJob, now time.Time) {
	cfg := p.Settings
	regular := p.State.Regular
	if regular == nil {
		regular = p.Next
	}
	if cfg.JitterPercent == 0 {
		next := cfg.nextSlot(*regular, now)
		regular = &next
	} else if job.Purpose == "routine" || !regular.After(now) {
		base := job.Sent
		if base.IsZero() || job.Purpose != "routine" {
			base = now
		}
		interval := time.Duration(cfg.IntervalMinutes) * time.Minute
		width := cfg.spread(interval)
		lower := max(time.Minute, interval-width)
		wait := lower + jitterDelay(interval+width-lower)
		next := base.Add(wait)
		if !next.After(now) {
			next = now.Add(wait)
		}
		regular = &next
	}
	p.State.Regular, p.Next = regular, regular
	if p.State.Next == nil {
		return
	}
	// The configured waits are minima. Reserve the remaining request
	// timeouts and polling ticks before adding any extra delay.
	remaining := (cfg.Timeout + 2) * (3 - p.State.Wrong)
	if p.State.Wrong == 1 {
		remaining += cfg.SecondSeconds
	}
	slack := p.State.Deadline.Sub(*p.State.Next) - time.Duration(remaining)*time.Second
	delay := jitterDelay(min(slack, cfg.spread(p.State.Next.Sub(now))))
	next := p.State.Next.Add(delay)
	p.State.Next, p.Next = &next, &next
}
