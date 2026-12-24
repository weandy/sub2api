//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyPostgresReplay(t *testing.T) {
	ctx := context.Background()
	s := NewCandyStore(integrationDB)
	account := time.Now().UnixMicro()
	overview, err := s.Overview(ctx, account)
	require.NoError(t, err)
	require.Empty(t, overview.Rules)
	require.Equal(t, int64(10000000), overview.Budget.DailyMicros)
	rule := candy.Rule{Settings: candy.Defaults(), Target: candy.Target{
		AccountID: account, Model: "test-model", Mapped: "test-upstream", Protocol: "responses", Auth: "oauth", Version: candy.Version,
	}}
	rule.Settings.Enabled = true
	rule, err = s.SaveRule(ctx, rule)
	require.NoError(t, err)
	check, err := s.Overview(ctx, account)
	require.NoError(t, err)
	require.Equal(t, overview.ForecastMicros+720000, check.ForecastMicros)
	when := time.Now().UTC().Add(-3 * time.Minute)
	sample := func(at int, text string) candy.Sample {
		return candy.Sample{Key: fmt.Sprintf("private-key-%d-%d", account, at), Outcome: "complete", Text: text, At: when.Add(time.Duration(at) * time.Second)}
	}
	batch := []candy.Sample{sample(0, "29"), sample(30, "29"), sample(90, "29")}
	completed := make(chan error, 2)
	for range 2 {
		go func() { _, err := s.Record(ctx, rule, false, batch); completed <- err }()
	}
	var successes int
	for range 2 {
		err := <-completed
		if err == nil {
			successes++
		} else {
			require.ErrorIs(t, err, candy.ErrTiming)
		}
	}
	require.Equal(t, 1, successes)
	_, err = s.Record(ctx, rule, true, batch[:1])
	require.ErrorIs(t, err, candy.ErrDuplicate)
	// Roll back a preceding clear when a later row in the same batch is duplicated.
	duplicate := sample(120, "29")
	duplicate.Key = batch[0].Key
	_, err = s.Record(ctx, rule, false, []candy.Sample{sample(100, "21"), duplicate})
	require.ErrorIs(t, err, candy.ErrDuplicate)
	_, err = s.Record(ctx, rule, true, []candy.Sample{sample(110, "private-text-canary")})
	require.NoError(t, err)
	s = NewCandyStore(integrationDB)
	check, err = s.Overview(ctx, account)
	require.NoError(t, err)
	require.Equal(t, 3, check.Rules[0].State.Wrong)
	history, err := s.History(ctx, account, rule.ID, 1, 1)
	require.NoError(t, err)
	require.Len(t, history.Items, 4)
	require.Equal(t, candy.Counts{Wrong: 1, Confirmed: 1, Followups: 2, Diagnostics: 1}, history.Counts)
	require.Empty(t, history.Items[0].Answer)
	require.True(t, history.Items[1].Confirmed)
	var stored string
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT json_agg(o)::text FROM candy_observations o WHERE rule_id=$1", rule.ID).Scan(&stored))
	require.NotContains(t, stored, "private-")
	other, err := s.History(ctx, account+1, rule.ID, 7, 1)
	require.NoError(t, err)
	require.Empty(t, other.Items)
	drift := rule
	drift.Target.Mapped = "different"
	_, err = s.Record(ctx, drift, false, []candy.Sample{sample(120, "21")})
	require.ErrorIs(t, err, candy.ErrConflict)
	revised, err := s.SaveRule(ctx, rule)
	require.NoError(t, err)
	require.Equal(t, rule.Revision+1, revised.Revision)
	require.Zero(t, revised.State.Wrong)
	_, err = s.SaveRule(ctx, rule)
	require.ErrorIs(t, err, candy.ErrConflict)
	_, err = s.Record(ctx, rule, false, []candy.Sample{sample(120, "21")})
	require.ErrorIs(t, err, candy.ErrConflict)
	history, err = s.History(ctx, account, rule.ID, 30, 1)
	require.NoError(t, err)
	require.Len(t, history.Items, 4)
}
