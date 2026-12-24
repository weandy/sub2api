package candy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCandyProbeSchedule(t *testing.T) {
	now := time.Date(2026, 12, 24, 23, 55, 0, 0, beijing)
	cfg := ProbeSettings{Settings: Defaults(), JitterPercent: 15, Offset: 5, Timeout: 90}
	slots := make(map[time.Time]bool)
	for range 100 {
		first := cfg.firstProbe(now)
		require.GreaterOrEqual(t, first.Sub(now), 5*time.Minute)
		require.LessOrEqual(t, first.Sub(now), 14*time.Minute)
		p := ProbePlan{Settings: cfg, Next: &first}
		p.State.advance(cfg.Settings, "routine", first, first, &ProbeResult{Verdict: "wrong"})
		p.scheduleNext(probeJob{Purpose: "routine", Sent: first}, first)
		regular := *p.State.Regular
		slots[regular] = true
		require.GreaterOrEqual(t, regular.Sub(first), 51*time.Minute)
		require.LessOrEqual(t, regular.Sub(first), 69*time.Minute)
		second := *p.Next
		require.GreaterOrEqual(t, second.Sub(first), 30*time.Second)
		require.LessOrEqual(t, second.Sub(first), 34500*time.Millisecond)
		p.State.advance(cfg.Settings, "confirmation", second, second, &ProbeResult{Verdict: "wrong"})
		p.scheduleNext(probeJob{Purpose: "confirmation", Sent: second}, second)
		require.Equal(t, regular, *p.State.Regular)
		require.GreaterOrEqual(t, p.Next.Sub(second), time.Minute)
		require.LessOrEqual(t, p.Next.Sub(second), 69*time.Second)
	}
	require.Greater(t, len(slots), 1)
	cfg.WindowMinutes = 2
	p := ProbePlan{Settings: cfg, Next: &now}
	p.State.advance(cfg.Settings, "routine", now, now, &ProbeResult{Verdict: "wrong"})
	p.scheduleNext(probeJob{Purpose: "routine", Sent: now}, now)
	require.Equal(t, 30*time.Second, p.Next.Sub(now))
	cfg.JitterPercent = 0
	require.Equal(t, now.Add(5*time.Minute), cfg.firstProbe(now))
	p = ProbePlan{Settings: cfg, Next: &now}
	p.scheduleNext(probeJob{Purpose: "routine"}, now.Add(8*time.Hour))
	require.Equal(t, 9*time.Hour, p.Next.Sub(now))
}
