//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpsUsageInsightsIntegrationBalanceAndPaging(t *testing.T) {
	ctx := context.Background()
	repo := NewOpsRepository(integrationDB)
	start := time.Date(2042, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	const prefix = "ops-insights-balance-"
	defer func() {
		_, err := integrationDB.ExecContext(ctx, "DELETE FROM ops_error_logs WHERE request_id LIKE $1", prefix+"%")
		require.NoError(t, err)
	}()
	insert := func(suffix string, when time.Time, changes string) int64 {
		t.Helper()
		var id int64
		err := integrationDB.QueryRowContext(ctx, `
INSERT INTO ops_error_logs (
  request_id, created_at, error_phase, error_type, error_owner, error_source,
  status_code, is_business_limited, user_id, api_key_id, group_id, error_message, request_path, requested_model
) VALUES ($1, $2, 'request', 'api_error', 'client', 'client_request', 403, true,
          101, 102, 103, 'Insufficient account balance', '/v1/responses', 'fixture') RETURNING id`,
			prefix+suffix, when).Scan(&id)
		require.NoError(t, err)
		if changes != "" {
			_, err := integrationDB.ExecContext(ctx, "UPDATE ops_error_logs SET "+changes+" WHERE id=$1", id)
			require.NoError(t, err)
		}
		return id
	}
	latest := start.Add(10 * time.Minute)
	normal := []int64{
		insert("auth-openai", start, ""),
		insert("auth-google", start.Add(time.Second), "group_id=111"),
		insert("tokens", latest, "error_type='billing_error', error_message='insufficient balance', request_path='/v1/responses/input_tokens', is_count_tokens=true"),
		insert("live", latest, "error_type='billing_error', error_message='insufficient balance', request_path='/v1/live', user_id=104"),
		insert("tie-winner", latest, "group_id=112"),
	}
	negatives := []string{
		"error_type='billing_error', error_message='insufficient balance'",
		"error_type='billing_error', error_message='insufficient balance', request_path='/v1/responses/input_tokens'",
		"error_message='Subscription quota exceeded'",
		"error_message='IP not allowed'",
		"is_business_limited=false",
		"error_phase='auth'",
		"error_owner='provider'",
		"error_source='upstream_http'",
		"user_id=NULL",
		"api_key_id=NULL",
		"account_id=321",
		"upstream_status_code=0",
		"upstream_status_code=403",
		"upstream_error_message='upstream marker'",
		"upstream_error_detail='upstream marker'",
		"upstream_errors='null'::jsonb",
		"upstream_errors='[]'::jsonb",
		"error_source=NULL",
		"error_message=NULL",
		"status_code=429",
		"error_type='cyber_policy', status_code=200, stream=true",
	}
	for i, changes := range negatives {
		insert(fmt.Sprintf("negative-%d", i), latest, changes)
	}
	insert("recovered", latest, "error_phase='upstream', status_code=200, upstream_status_code=403")
	insert("before", start.Add(-time.Second), "")
	insert("after", end, "")
	filter := &service.OpsErrorLogFilter{StartTime: &start, EndTime: &end, View: "all", PageSize: 2, UsageInsights: true, BalanceMode: "hide"}
	hidden, err := repo.ListErrorLogs(ctx, filter)
	require.NoError(t, err)
	require.Equal(t, len(negatives), hidden.Total)
	require.EqualValues(t, len(negatives)+len(normal), hidden.Insights.RawTotal)
	for _, dimension := range [][]service.OpsUsageBucket{hidden.Insights.ByErrorType, hidden.Insights.ByAccount, hidden.Insights.ByGroup, hidden.Insights.ByModel} {
		var total int64
		for _, bucket := range dimension {
			total += bucket.Count
		}
		require.Equal(t, hidden.Insights.RawTotal, total)
	}

	filter.BalanceMode = "collapse"
	for _, column := range []string{"created_at", "model", "status_code"} {
		for _, order := range []string{"asc", "desc"} {
			filter.SetSort(column, order)
			seen := make(map[int64]bool)
			visible := len(negatives) + 1
			for page := 1; page <= (visible+1)/2; page++ {
				filter.Page = page
				result, err := repo.ListErrorLogs(ctx, filter)
				require.NoError(t, err)
				require.Equal(t, visible, result.Total)
				for _, row := range result.Errors {
					require.False(t, seen[row.ID], "duplicate row")
					seen[row.ID] = true
					if row.ID == normal[4] {
						require.EqualValues(t, len(normal), row.CollapsedCount)
					} else {
						require.Zero(t, row.CollapsedCount)
					}
				}
			}
			require.Len(t, seen, visible)
			require.True(t, seen[normal[4]])
			for _, id := range normal[:4] {
				require.False(t, seen[id])
			}
		}
	}
	userID := int64(104)
	filter.UserID = &userID
	filter.Page = 1
	scoped, err := repo.ListErrorLogs(ctx, filter)
	require.NoError(t, err)
	require.EqualValues(t, 1, scoped.Insights.RawTotal)
	require.Len(t, scoped.Errors, 1)
	require.Equal(t, normal[3], scoped.Errors[0].ID)
	require.Zero(t, scoped.Errors[0].CollapsedCount)
	filter.BalanceMode = "hide"
	scoped, err = repo.ListErrorLogs(ctx, filter)
	require.NoError(t, err)
	require.EqualValues(t, 1, scoped.Insights.RawTotal)
	require.Zero(t, scoped.Total)
	require.Empty(t, scoped.Errors)
	filter.UserID, filter.BalanceMode = nil, "collapse"

	filter.Page, filter.PageSize = 1, 100
	filter.StatusCodes = []int{403, 429}
	bypass, err := repo.ListErrorLogs(ctx, filter)
	require.NoError(t, err)
	require.EqualValues(t, bypass.Total, bypass.Insights.RawTotal)
	for _, row := range bypass.Errors {
		require.Zero(t, row.CollapsedCount)
	}
	filter.UsageInsights = false
	regular, err := repo.ListErrorLogs(ctx, filter)
	require.NoError(t, err)
	require.Equal(t, regular.Total, bypass.Total)
	require.Nil(t, regular.Insights)

	filter.UsageInsights, filter.StatusCodes = true, nil
	filter.Query, filter.BalanceMode, filter.Page = "insufficient account balance", "collapse", 99
	beyond, err := repo.ListErrorLogs(ctx, filter)
	require.NoError(t, err)
	require.Empty(t, beyond.Errors)
	require.Positive(t, beyond.Total)
	filter.Query = "no matching error 5e14d7"
	empty, err := repo.ListErrorLogs(ctx, filter)
	require.NoError(t, err)
	require.Zero(t, empty.Total)
	require.Empty(t, empty.Insights.ByGroup)
	require.NotNil(t, empty.Insights.ByGroup)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = repo.ListErrorLogs(cancelled, filter)
	require.ErrorIs(t, err, context.Canceled)
}

func TestOpsUsageInsightsIntegrationTopBuckets(t *testing.T) {
	ctx := context.Background()
	repo := NewOpsRepository(integrationDB)
	start := time.Date(2042, 8, 2, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	defer func() {
		_, err := integrationDB.ExecContext(ctx, "DELETE FROM ops_error_logs WHERE request_id='ops-insights-buckets'")
		require.NoError(t, err)
	}()
	accountIDs := make([]int64, 2)
	for i := range accountIDs {
		err := integrationDB.QueryRowContext(ctx, `
INSERT INTO accounts (name, platform, type) VALUES ('ops-insights-same-name', 'openai', 'oauth') RETURNING id`).Scan(&accountIDs[i])
		require.NoError(t, err)
		defer func(id int64) {
			_, err := integrationDB.ExecContext(ctx, "DELETE FROM accounts WHERE id=$1", id)
			require.NoError(t, err)
		}(accountIDs[i])
	}
	for i := 0; i < 13; i++ {
		var groupID any = int64(90000000 + i)
		accountID := groupID
		if i < len(accountIDs) {
			accountID = accountIDs[i]
		}
		model := fmt.Sprintf("model-%02d", i)
		var requested any = model
		if i == 0 {
			model, requested = "other", ""
		}
		if i == 1 {
			model, requested = "", nil
		}
		if i == 12 {
			accountID, groupID = nil, nil
		}
		_, err := integrationDB.ExecContext(ctx, `
INSERT INTO ops_error_logs
(request_id,created_at,error_phase,error_type,status_code,account_id,group_id,model,requested_model,error_body)
VALUES ('ops-insights-buckets',$1,'request',$2,500,$3,$4,$5,$6,'private-body-marker')`,
			start, fmt.Sprintf("type-%02d", i), accountID, groupID, model, requested)
		require.NoError(t, err)
	}
	result, err := repo.ListErrorLogs(ctx, &service.OpsErrorLogFilter{StartTime: &start, EndTime: &end, View: "all", UsageInsights: true})
	require.NoError(t, err)
	insights := result.Insights
	require.EqualValues(t, 13, insights.RawTotal)
	require.Len(t, insights.ByAccount, 12)
	require.Len(t, insights.ByGroup, 12)
	require.Len(t, insights.ByErrorType, 11)
	require.Len(t, insights.ByModel, 11)
	require.Equal(t, service.OpsUsageBucket{Kind: "value", Key: fmt.Sprint(accountIDs[0]), Label: "ops-insights-same-name", Count: 1}, insights.ByAccount[0])
	require.Equal(t, service.OpsUsageBucket{Kind: "value", Key: fmt.Sprint(accountIDs[1]), Label: "ops-insights-same-name", Count: 1}, insights.ByAccount[1])
	require.Equal(t, service.OpsUsageBucket{Kind: "value", Key: "90000002", Label: "#90000002", Count: 1}, insights.ByAccount[2])
	require.Equal(t, service.OpsUsageBucket{Kind: "unassigned", Count: 1}, insights.ByAccount[10])
	require.Equal(t, service.OpsUsageBucket{Kind: "other", Count: 2}, insights.ByAccount[11])
	require.Contains(t, insights.ByModel, service.OpsUsageBucket{Kind: "unknown", Count: 1})
	// 单独筛选历史模型，证明空请求模型回退且模型名 other 与尾部桶独立。
	filter := &service.OpsErrorLogFilter{StartTime: &start, EndTime: &end, View: "all", UsageInsights: true, ErrorTypesAny: []string{"type-00"}}
	filtered, err := repo.ListErrorLogs(ctx, filter)
	require.NoError(t, err)
	require.Equal(t, []service.OpsUsageBucket{{Kind: "value", Key: "other", Label: "other", Count: 1}}, filtered.Insights.ByModel)
}

func TestOpsUsageInsightsIntegrationRepeatableRead(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2042, 8, 3, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	defer func() {
		_, err := integrationDB.ExecContext(ctx, "DELETE FROM ops_error_logs WHERE request_id='ops-insights-snapshot'")
		require.NoError(t, err)
	}()
	insert := func() {
		t.Helper()
		_, err := integrationDB.ExecContext(ctx, `
INSERT INTO ops_error_logs (request_id, created_at, error_phase, error_type, status_code)
VALUES ('ops-insights-snapshot', $1, 'request', 'api_error', 500)`, start)
		require.NoError(t, err)
	}
	insert()
	filter := &service.OpsErrorLogFilter{StartTime: &start, EndTime: &end, View: "all", UsageInsights: true}
	where, args := buildOpsErrorLogsWhere(filter)
	tx, err := integrationDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	insights, _, err := queryOpsUsageInsights(ctx, tx, where, args)
	require.NoError(t, err)
	require.EqualValues(t, 1, insights.RawTotal)
	insert()
	page, err := queryOpsErrorPage(ctx, tx, filter, where, args, 1, 20, 1)
	require.NoError(t, err)
	require.Len(t, page.Errors, 1)
	require.NoError(t, tx.Commit())
	next, err := NewOpsRepository(integrationDB).ListErrorLogs(ctx, filter)
	require.NoError(t, err)
	require.Len(t, next.Errors, 2)
	require.EqualValues(t, 2, next.Insights.RawTotal)

	for _, window := range []time.Duration{time.Hour, 24 * time.Hour, 30 * 24 * time.Hour} {
		until := start.Add(window)
		planFilter := *filter
		planFilter.EndTime = &until
		planWhere, planArgs := buildOpsErrorLogsWhere(&planFilter)
		rows, err := integrationDB.QueryContext(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+opsUsageInsightsSQL(planWhere), planArgs...)
		require.NoError(t, err)
		for rows.Next() {
			var line string
			require.NoError(t, rows.Scan(&line))
			t.Logf("%s %s", window, line)
		}
		require.NoError(t, rows.Err())
		require.NoError(t, rows.Close())
	}
}
