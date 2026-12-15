//go:build unit

package repository

import (
	"context"
	"database/sql/driver"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

var opsUsageInsightColumns = []string{"mask", "item_kind", "item_key", "label", "n", "balance_n"}

func usageInsightRows(raw, balance int64) *sqlmock.Rows {
	rows := sqlmock.NewRows(opsUsageInsightColumns)
	if raw > 0 {
		rows.AddRow(7, "value", "api_error", "api_error", raw, balance).
			AddRow(11, "unassigned", "", "", raw, balance).
			AddRow(13, "value", "88", "#88", raw, balance).
			AddRow(14, "unknown", "", "", raw, balance)
	}
	return rows.AddRow(15, "total", "", "", raw, balance)
}

func usageInsightPage(ids ...int64) *sqlmock.Rows {
	columns := make([]string, 35)
	for i := range columns {
		columns[i] = fmt.Sprint(i)
	}
	rows := sqlmock.NewRows(columns)
	for _, id := range ids {
		rows.AddRow(id, time.Unix(0, 0), "request", "api_error", "client", "client_request", "P2", 403,
			"", "", false, nil, nil, "", "", "", "test", nil, "", nil, nil, "", nil, "", nil,
			"", false, "", "", "", "", "", nil, "", nil)
	}
	return rows
}

func TestOpsUsageInsightsQueryAndPagination(t *testing.T) {
	for _, tc := range []struct {
		name, mode     string
		statuses       []int
		page           int
		raw, balance   int64
		representative bool
		ids            []int64
		visible        int
		hidden         bool
	}{
		{"hide", "hide", nil, 1, 5, 3, false, []int64{1, 2}, 2, true},
		{"collapse", "collapse", nil, 1, 5, 3, true, []int64{1, 52}, 3, true},
		{"collapse other page", "collapse", nil, 2, 5, 3, true, []int64{2}, 3, true},
		{"single collapse", "collapse", nil, 1, 2, 1, false, []int64{1, 2}, 2, false},
		{"bypass 403", "hide", []int{403, 429}, 1, 5, 3, false, []int64{1, 2}, 5, false},
		{"1403 no bypass", "hide", []int{1403}, 1, 2, 1, false, []int64{1}, 1, true},
		{"all hidden", "hide", nil, 1, 3, 3, false, nil, 0, true},
		{"empty", "collapse", nil, 1, 0, 0, false, nil, 0, false},
		{"beyond last page", "hide", nil, 5, 5, 3, false, nil, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			filter := &service.OpsErrorLogFilter{
				UsageInsights: true, BalanceMode: tc.mode, StatusCodes: tc.statuses,
				Page: tc.page, PageSize: 2, View: "all", Query: "' input",
				SortBy: "status_code", SortOrder: "asc",
			}
			where, args := buildOpsErrorLogsWhere(filter)
			require.NotContains(t, where, "input")
			arguments := make([]driver.Value, 0, len(args)+3)
			for _, item := range args {
				arguments = append(arguments, item)
			}
			mock.ExpectBegin()
			mock.ExpectQuery(regexp.QuoteMeta(opsUsageInsightsSQL(where))).WithArgs(arguments...).
				WillReturnRows(usageInsightRows(tc.raw, tc.balance)).RowsWillBeClosed()
			if tc.representative {
				mock.ExpectQuery(regexp.QuoteMeta("SELECT e.id FROM ops_error_logs e " + where + " AND (" + opsUsageBalance403SQL + ") ORDER BY e.created_at DESC, e.id DESC LIMIT 1")).
					WithArgs(arguments...).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(52))
				arguments = append(arguments, int64(52))
			}
			if len(tc.ids) > 0 {
				pattern := regexp.QuoteMeta(where)
				if tc.representative {
					pattern += regexp.QuoteMeta(" AND ((" + opsUsageBalance403SQL + ") IS NOT TRUE OR e.id = $" + itoa(len(args)+1) + ")")
				} else if tc.hidden {
					pattern += regexp.QuoteMeta(" AND (" + opsUsageBalance403SQL + ") IS NOT TRUE")
				}
				pattern += " ORDER BY " + regexp.QuoteMeta(opsErrorLogsOrderBy(filter)+
					" LIMIT $"+itoa(len(arguments)+1)+" OFFSET $"+itoa(len(arguments)+2))
				arguments = append(arguments, 2, (tc.page-1)*2)
				mock.ExpectQuery(pattern + "$").WithArgs(arguments...).WillReturnRows(usageInsightPage(tc.ids...)).RowsWillBeClosed()
			}
			mock.ExpectCommit()
			result, err := NewOpsRepository(db).ListErrorLogs(context.Background(), filter)
			require.NoError(t, err)
			require.Equal(t, tc.visible, result.Total)
			require.Equal(t, tc.raw, result.Insights.RawTotal)
			require.NotNil(t, result.Insights.ByAccount)
			require.Len(t, result.Errors, len(tc.ids))
			for i, row := range result.Errors {
				require.Equal(t, tc.ids[i], row.ID)
				if row.ID == 52 {
					require.Equal(t, tc.balance, row.CollapsedCount)
				} else {
					require.Zero(t, row.CollapsedCount)
				}
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestOpsUsageInsightsInconsistentCountsRollBack(t *testing.T) {
	for _, rows := range []*sqlmock.Rows{
		usageInsightRows(4, 5),
		sqlmock.NewRows(opsUsageInsightColumns).AddRow(15, "total", "", "", 2, 0),
		sqlmock.NewRows(opsUsageInsightColumns),
		usageInsightRows(1, 0).RowError(1, fmt.Errorf("row failure")),
	} {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		filter := &service.OpsErrorLogFilter{UsageInsights: true}
		mock.ExpectBegin()
		mock.ExpectQuery("GROUPING SETS").WillReturnRows(rows).RowsWillBeClosed()
		mock.ExpectRollback()
		result, err := NewOpsRepository(db).ListErrorLogs(context.Background(), filter)
		require.Error(t, err)
		require.Nil(t, result)
		require.NoError(t, mock.ExpectationsWereMet())
		db.Close()
	}
}
