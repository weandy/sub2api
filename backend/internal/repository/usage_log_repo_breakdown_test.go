//go:build unit

package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestResolveEndpointColumn(t *testing.T) {
	tests := []struct {
		endpointType string
		want         string
	}{
		{"inbound", "ul.inbound_endpoint"},
		{"upstream", "ul.upstream_endpoint"},
		{"path", "ul.inbound_endpoint || ' -> ' || ul.upstream_endpoint"},
		{"", "ul.inbound_endpoint"},        // default
		{"unknown", "ul.inbound_endpoint"}, // fallback
	}

	for _, tc := range tests {
		t.Run(tc.endpointType, func(t *testing.T) {
			got := resolveEndpointColumn(tc.endpointType)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestResolveModelDimensionExpression(t *testing.T) {
	tests := []struct {
		modelType string
		want      string
	}{
		{usagestats.ModelSourceRequested, "COALESCE(NULLIF(TRIM(requested_model), ''), model)"},
		{usagestats.ModelSourceUpstream, "COALESCE(NULLIF(TRIM(upstream_model), ''), model)"},
		{usagestats.ModelSourceMapping, "(COALESCE(NULLIF(TRIM(requested_model), ''), model) || ' -> ' || COALESCE(NULLIF(TRIM(upstream_model), ''), model))"},
		{"", "COALESCE(NULLIF(TRIM(requested_model), ''), model)"},
		{"invalid", "COALESCE(NULLIF(TRIM(requested_model), ''), model)"},
	}

	for _, tc := range tests {
		t.Run(tc.modelType, func(t *testing.T) {
			got := resolveModelDimensionExpression(tc.modelType)
			require.Equal(t, tc.want, got)
		})
	}
}

func userBreakdownMockColumns() []string {
	return []string{
		"user_id", "email", "requests", "input_tokens", "output_tokens",
		"cache_tokens", "total_tokens", "cost", "actual_cost", "account_cost",
		"cache_n", "cache_rate_avg", "cache_rate_weighted",
		"cache_read_tokens", "cache_creation_tokens", "cache_input_tokens",
	}
}

func TestGetUserBreakdownStatsRequestTypeIncludesLegacyFallback(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	requestType := int16(service.RequestTypeStream)

	legacyFilter := `(ul.request_type = $3 OR (ul.request_type = 0 AND ul.stream = TRUE AND ul.openai_ws_mode = FALSE))`
	mock.ExpectQuery(regexp.QuoteMeta(legacyFilter)).
		WithArgs(start, end, requestType).
		WillReturnRows(sqlmock.NewRows(userBreakdownMockColumns()))

	rows, err := repo.GetUserBreakdownStats(context.Background(), start, end, usagestats.UserBreakdownDimension{
		RequestType: &requestType,
	}, 0)

	require.NoError(t, err)
	require.Empty(t, rows)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetUserBreakdownStatsFiltersNativeCompactionV2(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	nativeCompactionV2 := true

	mock.ExpectQuery(regexp.QuoteMeta("AND ul.native_compaction_v2 = $3")).
		WithArgs(start, end, true).
		WillReturnRows(sqlmock.NewRows(userBreakdownMockColumns()))

	rows, err := repo.GetUserBreakdownStats(context.Background(), start, end, usagestats.UserBreakdownDimension{
		NativeCompactionV2: &nativeCompactionV2,
	}, 0)

	require.NoError(t, err)
	require.Empty(t, rows)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetUserBreakdownStatsCacheRateScanAndSortOrder(t *testing.T) {
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)

	t.Run("scans dual cache rate metrics including zero and empty samples", func(t *testing.T) {
		db, mock := newSQLMock(t)
		repo := &usageLogRepository{sql: db}

		mock.ExpectQuery(`(?s)COALESCE\(ul\.image_count,\s*0\)\s*=\s*0.*::numeric.*FILTER \(WHERE ok\).*ORDER BY cache_rate_avg ASC NULLS LAST, total_tokens DESC, user_id ASC LIMIT 50`).
			WithArgs(start, end).
			WillReturnRows(sqlmock.NewRows(userBreakdownMockColumns()).
				AddRow(int64(1), "zero@test.com", int64(4), int64(100), int64(20), int64(0), int64(120), 0.2, 0.2, 0.15, int64(4), 0.0, 0.0, int64(0), int64(0), int64(100)).
				AddRow(int64(2), "hit@test.com", int64(10), int64(50), int64(30), int64(950), int64(1030), 0.5, 0.4, 0.35, int64(9), 42.5, 90.0, int64(900), int64(50), int64(50)).
				AddRow(int64(3), "img@test.com", int64(5), int64(0), int64(0), int64(0), int64(0), 0.2, 0.2, 0.2, int64(0), nil, nil, int64(0), int64(0), int64(0)))

		rows, err := repo.GetUserBreakdownStats(context.Background(), start, end, usagestats.UserBreakdownDimension{
			SortBy:    "cache_rate_avg",
			SortOrder: "asc",
		}, 50)
		require.NoError(t, err)
		require.Len(t, rows, 3)

		require.NotNil(t, rows[0].CacheRate)
		require.Equal(t, int64(4), rows[0].CacheRate.N)
		require.NotNil(t, rows[0].CacheRate.AvgPct)
		require.Equal(t, 0.0, *rows[0].CacheRate.AvgPct)
		require.NotNil(t, rows[0].CacheRate.WeightedPct)
		require.Equal(t, 0.0, *rows[0].CacheRate.WeightedPct)

		require.NotNil(t, rows[1].CacheRate)
		require.Equal(t, int64(9), rows[1].CacheRate.N)
		require.InDelta(t, 42.5, *rows[1].CacheRate.AvgPct, 1e-9)
		require.InDelta(t, 90.0, *rows[1].CacheRate.WeightedPct, 1e-9)
		require.Equal(t, int64(900), rows[1].CacheRate.CacheReadTokens)
		require.Equal(t, int64(50), rows[1].CacheRate.CacheCreationTokens)
		require.Equal(t, int64(50), rows[1].CacheRate.InputTokens)

		require.NotNil(t, rows[2].CacheRate)
		require.Equal(t, int64(0), rows[2].CacheRate.N)
		require.Nil(t, rows[2].CacheRate.AvgPct)
		require.Nil(t, rows[2].CacheRate.WeightedPct)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("supports bidirectional sort order with allowlist fallback and nulls last", func(t *testing.T) {
		cases := []struct {
			name      string
			sortBy    string
			sortOrder string
			wantOrder string
		}{
			{"weighted desc", "cache_rate_weighted", "desc", "ORDER BY cache_rate_weighted DESC NULLS LAST, total_tokens DESC, user_id ASC"},
			{"weighted asc", "cache_rate_weighted", "ASC", "ORDER BY cache_rate_weighted ASC NULLS LAST, total_tokens DESC, user_id ASC"},
			{"total_tokens asc", "total_tokens", "asc", "ORDER BY total_tokens ASC, user_id ASC"},
			{"requests asc", "requests", "asc", "ORDER BY requests ASC, total_tokens DESC, user_id ASC"},
			{"invalid fallback", "drop table", "sideways", "ORDER BY actual_cost DESC, total_tokens DESC, user_id ASC"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				db, mock := newSQLMock(t)
				repo := &usageLogRepository{sql: db}
				mock.ExpectQuery(regexp.QuoteMeta(tc.wantOrder)).
					WithArgs(start, end).
					WillReturnRows(sqlmock.NewRows(userBreakdownMockColumns()))

				_, err := repo.GetUserBreakdownStats(context.Background(), start, end, usagestats.UserBreakdownDimension{
					SortBy:    tc.sortBy,
					SortOrder: tc.sortOrder,
				}, 0)
				require.NoError(t, err)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})
}
