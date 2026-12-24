package candy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCandyShadowEligibility(t *testing.T) {
	at := time.Now()
	later := at.Add(time.Hour)
	cfg := ShadowSettings{Revision: 1, Enabled: true, Fresh: 30, Spare: 1, Sample: 100, Samples: 30}
	source := shadowProof{Plan: 1, Event: 11, Confirmed: &at, Deadline: &later, Mapped: "direct", ValidUntil: later, Updated: at, Supply: &supplyMessage{Baseline: true, Domain: "A", Limit: 100, Until: later}}
	key := shadowScope{1, 7, "public", "responses", "high"}
	alt := key
	alt.account = 2
	c := ShadowCandidate{Account: 2, Updated: at, Known: true, Used: 1, Capacity: 2}
	snap := &shadowSnapshot{at: at, configs: map[int64]ShadowSettings{1: cfg}, proofs: map[shadowScope]shadowProof{key: source}}
	a := ShadowAttempt{at: at, snap: snap, scope: key, mapped: "direct", updated: at, order: ShadowOrder{Path: "legacy", Remaining: 1, Candidates: []ShadowCandidate{c}}}
	fresh := func() shadowProof {
		return shadowProof{Plan: 2, Correct: &at, Updated: at, ValidUntil: later, Mapped: "direct", Supply: &supplyMessage{Domain: "b", Price: 100, Limit: 100, Baseline: true, Discount: true, Until: later, Market: cacheProof{9000, 10000, 30}, Continuation: cacheProof{9000, 10000, 30}}}
	}
	for _, tc := range []struct {
		reason string
		change func(*shadowProof, *ShadowCandidate)
	}{
		{"route", func(p *shadowProof, _ *ShadowCandidate) { p.Mapped = "other" }},
		{"route", func(p *shadowProof, _ *ShadowCandidate) { p.Updated = time.Time{} }},
		{"risk", func(p *shadowProof, _ *ShadowCandidate) { p.Event = 22 }},
		{"baseline", func(p *shadowProof, _ *ShadowCandidate) { p.Supply.Baseline = false }},
		{"same_domain", func(p *shadowProof, _ *ShadowCandidate) { p.Supply.Domain = "a" }},
		{"discount", func(p *shadowProof, _ *ShadowCandidate) { p.Supply.Discount = false }},
		{"price", func(p *shadowProof, _ *ShadowCandidate) { p.Supply.Limit = 200; p.Supply.Price = 101 }},
		{"market", func(p *shadowProof, _ *ShadowCandidate) { p.Supply.Market.Hits-- }},
		{"continuation", func(p *shadowProof, _ *ShadowCandidate) { p.Supply.Continuation.Hits-- }},
		{"samples", func(p *shadowProof, _ *ShadowCandidate) { p.Supply.Continuation.Samples-- }},
		{"load", func(_ *shadowProof, c *ShadowCandidate) { c.Known = false }},
		{"capacity", func(_ *shadowProof, c *ShadowCandidate) { c.Used++ }},
		{"capacity", func(_ *shadowProof, c *ShadowCandidate) { c.Waiting++ }},
		{"supply", func(p *shadowProof, _ *ShadowCandidate) { p.Supply.Until = at }},
		{"quality", func(p *shadowProof, _ *ShadowCandidate) { old := at.Add(-30 * time.Minute); p.Correct = &old }},
		{"quality", func(p *shadowProof, _ *ShadowCandidate) { p.Correct = &later }},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			p, item := fresh(), c
			tc.change(&p, &item)
			snap.proofs[alt] = p
			a.order.Candidates[0] = item
			result := a.decide()
			require.Equal(t, tc.reason, result.Reason)
			require.Equal(t, result.Actual, result.Proposed)
		})
	}
	snap.proofs[alt] = fresh()
	a.order.Candidates = []ShadowCandidate{{Account: 3}, c}
	a.order.Remaining = 2
	chosen := a.decide()
	require.Equal(t, "switch", chosen.Outcome)
	require.EqualValues(t, 2, chosen.Proposed)
	require.Len(t, chosen.Checks, 2)
	require.Equal(t, chosen, a.decide())
	a.at = later
	require.Equal(t, "expired", a.decide().Reason)
	a.at = at
	a.scope.effort = "low"
	require.Equal(t, "unmatched", a.decide().Reason)
	a.scope = key
	a.order = ShadowOrder{Path: "scored"}
	require.Equal(t, "no_alternative", a.decide().Reason)
	a.order.Remaining = 20
	require.Equal(t, "truncated", a.decide().Reason)
	for _, a.block = range []string{"sticky", "wait", "bound", "websocket"} {
		require.Equal(t, "keep", a.decide().Outcome)
	}
	a.block = ""
	snap.proofs[key] = shadowProof{Plan: 1, Block: "supply"}
	require.Equal(t, "no_event", a.decide().Reason)
	require.Nil(t, a.decide().Drill)
	cfg.Drill, cfg.BackupFresh = true, 90
	snap.configs[1] = cfg
	source.Event, source.Confirmed, source.Deadline = 0, nil, nil
	snap.proofs[key] = source
	backup := fresh()
	older := at.Add(-45 * time.Minute)
	backup.Correct = &older
	snap.proofs[alt] = backup
	a.order = ShadowOrder{Path: "legacy", Remaining: 1, Candidates: []ShadowCandidate{c}}
	result := a.decide()
	require.Equal(t, "no_event", result.Reason)
	require.Equal(t, "switch", result.Drill.Outcome)
	require.True(t, result.Drill.Spare)
	a.block = "sticky"
	require.Equal(t, "keep", a.decide().Drill.Outcome)
	a.block = ""
	backup.Supply = nil
	snap.proofs[alt] = backup
	require.Equal(t, "unknown", a.decide().Drill.Outcome)
	require.True(t, a.decide().Drill.Spare)
}

func TestCandyShadowQueue(t *testing.T) {
	s := &Shadow{queue: make(chan *ShadowAttempt, 1)}
	require.False(t, s.Watching(1))
	snap := &shadowSnapshot{at: time.Now().Add(-time.Minute), configs: map[int64]ShadowSettings{1: {Enabled: true, Sample: 100}}}
	s.current.Store(snap)
	require.False(t, s.Watching(1))
	snap.at = time.Now()
	for range 2 {
		a := s.Begin(1, 1, time.Now(), "unknown-model", "chat", ShadowOrder{})
		a.Submit("chat", "low", "unknown-model", "")
	}
	require.EqualValues(t, 1, s.dropped.Load())
	require.Empty(t, (<-s.queue).decide().Model)
}
