package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

func TestAccountCacheRateSummary(t *testing.T) {
	day := time.Date(2026, 12, 15, 0, 0, 0, 0, timezone.Location())
	asOf := day.Add(20 * time.Minute)
	start, end := day.AddDate(0, 0, -29), day.AddDate(0, 0, 1)
	for _, empty := range []bool{true, false} {
		db, mock := newSQLMock(t)
		repo := &usageLogRepository{sql: db}
		mock.ExpectQuery("TO_CHAR.*GROUP BY date").WithArgs(7, start, end).WillReturnRows(sqlmock.NewRows(make([]string, 6)))
		rows := sqlmock.NewRows(make([]string, 19))
		if empty {
			rows.AddRow(0, 0, nil, nil, 0, 0, 0, 0, nil, nil, 0, 0, 0, 0, nil, nil, 0, 0, 0)
		} else {
			rows.AddRow(123.5, 1, 2, 3, 4, 5, 6, 0, nil, nil, 0, 0, 0, 13, 14, 15, 16, 17, 18)
		}
		mock.ExpectQuery(`LEAST\(\$2::timestamptz, \$3::timestamptz, \$5::timestamptz\).*AVG\(duration_ms\) FILTER \(WHERE in_period\).*AS n_60m.*AS n_today.*AS n_period.*AS input_period`).
			WithArgs(7, day, asOf.Add(-time.Hour), asOf, start, end).WillReturnRows(rows)
		for _, query := range []string{"as model,", "TRIM\\(inbound_endpoint\\)", "TRIM\\(upstream_endpoint\\)"} {
			mock.ExpectQuery(query).WithArgs(start, end, 7).WillReturnRows(sqlmock.NewRows([]string{"empty"}))
		}
		resp, err := repo.GetAccountUsageStats(context.Background(), 7, start, end, asOf)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
		require.Nil(t, resp.Summary.Today)
		rates := resp.Summary.CacheRate
		if empty {
			require.Equal(t, &usagestats.AccountCacheRate{Period: &usagestats.CacheRateStats{}}, rates)
			require.Zero(t, resp.Summary.AvgDurationMs)
		} else {
			require.Equal(t, 123.5, resp.Summary.AvgDurationMs)
			require.Equal(t, 2.0, *rates.Last60m.AvgPct)
			require.Equal(t, usagestats.CacheRateStats{}, rates.Today)
			require.Equal(t, int64(13), rates.Period.N)
			require.Equal(t, 14.0, *rates.Period.AvgPct)
			require.Equal(t, 15.0, *rates.Period.WeightedPct)
			require.Equal(t, int64(16), rates.Period.CacheReadTokens)
			require.Equal(t, int64(17), rates.Period.CacheCreationTokens)
			require.Equal(t, int64(18), rates.Period.InputTokens)
		}
	}
}

func TestAccountCacheRateBatch(t *testing.T) {
	useGroupUsageRepositoryTestTimezone(t, "Asia/Shanghai")
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	ctx := context.Background()
	day := time.Date(2026, 12, 15, 0, 0, 0, 0, timezone.Location())
	asOf := day.Add(20 * time.Minute).UTC()
	empty, err := repo.GetAccountTodayStatsBatch(ctx, nil, asOf)
	require.NoError(t, err)
	require.Empty(t, empty)
	expect := func(rows *sqlmock.Rows) {
		mock.ExpectQuery(`FROM usage_logs WHERE account_id = ANY\(\$1::bigint\[\]\).*LEAST\(\$2::timestamptz, \$3::timestamptz\).*inp::numeric \+ rd \+ wr.*FILTER \(WHERE in_day\).*FILTER \(WHERE ok_60m\).*FILTER \(WHERE ok_today\).*GROUP BY account_id`).
			WithArgs("{7,8,9,10}", day, asOf.Add(-time.Hour), asOf).WillReturnRows(rows).RowsWillBeClosed()
	}
	ids := []int64{7, 8, 9, 10}
	columns := make([]string, 18)
	expect(sqlmock.NewRows(columns).
		AddRow(7, 2, 3, 4, 5, 6, 7, 8.1, 9.2, 10, 11, 12, 13, 14.3, 15.4, 16, 17, 18).
		AddRow(8, 0, 0, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, nil, nil, 0, 0, 0))
	result, err := repo.GetAccountTodayStatsBatch(ctx, ids, asOf)
	require.NoError(t, err)
	require.Len(t, result, 4)
	avg, weighted, dayAvg, dayWeighted := 8.1, 9.2, 14.3, 15.4
	require.Equal(t, &usagestats.AccountStats{Requests: 2, Tokens: 3, Cost: 4, StandardCost: 5, UserCost: 6, CacheRate: &usagestats.AccountCacheRate{
		Last60m: usagestats.CacheRateStats{N: 7, AvgPct: &avg, WeightedPct: &weighted, CacheReadTokens: 10, CacheCreationTokens: 11, InputTokens: 12},
		Today:   usagestats.CacheRateStats{N: 13, AvgPct: &dayAvg, WeightedPct: &dayWeighted, CacheReadTokens: 16, CacheCreationTokens: 17, InputTokens: 18},
	}}, result[7])
	require.Zero(t, *result[8].CacheRate.Last60m.AvgPct)
	require.Zero(t, *result[8].CacheRate.Last60m.WeightedPct)
	require.Equal(t, usagestats.CacheRateStats{}, result[8].CacheRate.Today)
	require.Equal(t, &usagestats.AccountCacheRate{}, result[9].CacheRate)
	require.NotSame(t, result[9].CacheRate, result[10].CacheRate)
	late := errors.New("late read")
	expect(sqlmock.NewRows(columns).AddRow(7, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18).RowError(0, late))
	_, err = repo.GetAccountTodayStatsBatch(ctx, ids, asOf)
	require.ErrorIs(t, err, late)
	expect(sqlmock.NewRows(columns).AddRow(7, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, "invalid"))
	_, err = repo.GetAccountTodayStatsBatch(ctx, ids, asOf)
	require.ErrorContains(t, err, "invalid")
	require.NoError(t, mock.ExpectationsWereMet())
}
