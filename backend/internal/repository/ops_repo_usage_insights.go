package repository

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

const opsUsageBalance403SQL = `(
  e.status_code = 403
  AND e.is_business_limited IS TRUE
  AND e.error_phase = 'request'
  AND e.error_owner = 'client'
  AND e.error_source = 'client_request'
  AND e.user_id IS NOT NULL AND e.api_key_id IS NOT NULL
  AND e.account_id IS NULL
  AND e.upstream_status_code IS NULL
  AND e.upstream_error_message IS NULL
  AND e.upstream_error_detail IS NULL
  AND e.upstream_errors IS NULL
  AND (
    (e.error_type = 'api_error'
     AND e.error_message = 'Insufficient account balance')
    OR
    (e.error_type = 'billing_error'
     AND e.error_message = 'insufficient balance'
     AND (
       (e.is_count_tokens IS TRUE AND e.request_path IN (
         '/v1/messages/count_tokens', '/messages/count_tokens',
         '/antigravity/v1/messages/count_tokens',
         '/v1/responses/input_tokens', '/responses/input_tokens',
         '/backend-api/codex/responses/input_tokens'
       ))
       OR e.request_path IN ('/v1/live', '/backend-api/codex/realtime/calls')
     ))
  )
) IS TRUE`

func opsUsageInsightsSQL(where string) string {
	return `WITH base AS (
  SELECT COALESCE(NULLIF(BTRIM(e.error_type), ''), '') AS type_key,
         e.account_id AS aid, e.group_id AS gid,
         COALESCE(NULLIF(BTRIM(e.requested_model), ''),
                  NULLIF(BTRIM(e.model), ''), '') AS model_key,
         (` + opsUsageBalance403SQL + `) AS balance_hit
  FROM ops_error_logs e
  ` + where + `
), grouped AS (
  SELECT GROUPING(type_key, aid, gid, model_key) AS mask,
         type_key, aid, gid, model_key,
         COUNT(*) AS n, COUNT(*) FILTER (WHERE balance_hit) AS balance_n
  FROM base
  GROUP BY GROUPING SETS ((type_key), (aid), (gid), (model_key), ())
), entries AS (
  SELECT mask,
         CASE mask WHEN 7 THEN type_key WHEN 11 THEN aid::text
                   WHEN 13 THEN gid::text WHEN 14 THEN model_key ELSE '' END AS item_key,
         CASE WHEN mask=11 AND aid IS NULL THEN 'unassigned'
              WHEN mask=13 AND gid IS NULL THEN 'unassigned'
              WHEN mask=7 AND type_key='' THEN 'unknown'
              WHEN mask=14 AND model_key='' THEN 'unknown'
              WHEN mask=15 THEN 'total' ELSE 'value' END AS item_kind,
         aid, gid, n, balance_n
  FROM grouped
), ranked AS (
  SELECT entries.*,
         ROW_NUMBER() OVER (
           PARTITION BY mask, (item_kind='unassigned')
           ORDER BY n DESC, aid ASC NULLS LAST, gid ASC NULLS LAST,
                    item_key COLLATE "C" ASC NULLS LAST
         ) AS pos
  FROM entries
), buckets AS (
  SELECT mask, item_kind, COALESCE(item_key, '') AS item_key,
         aid, gid, n, balance_n, pos
  FROM ranked WHERE pos <= 10
  UNION ALL
  SELECT mask, 'other', '', NULL::bigint, NULL::bigint,
         SUM(n)::bigint, 0::bigint, 11::bigint
  FROM ranked WHERE pos > 10 GROUP BY mask
)
SELECT b.mask, b.item_kind, b.item_key,
       CASE WHEN b.item_kind <> 'value' THEN ''
            WHEN b.mask=11 THEN COALESCE(NULLIF(BTRIM(a.name), ''), '#' || b.item_key)
            WHEN b.mask=13 THEN COALESCE(NULLIF(BTRIM(g.name), ''), '#' || b.item_key)
            ELSE b.item_key END AS label,
       b.n, b.balance_n
FROM buckets b
LEFT JOIN accounts a ON b.mask=11 AND a.id=b.aid
LEFT JOIN groups g ON b.mask=13 AND g.id=b.gid
ORDER BY b.mask,
         CASE b.item_kind WHEN 'unassigned' THEN 1 WHEN 'other' THEN 2 ELSE 0 END,
         b.pos`
}

func (r *opsRepository) listUsageErrorLogs(ctx context.Context, filter *service.OpsErrorLogFilter, where string, args []any, page, pageSize int) (*service.OpsErrorLogList, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	insights, balance, err := queryOpsUsageInsights(ctx, tx, where, args)
	if err != nil {
		return nil, err
	}
	visible := insights.RawTotal
	var representative int64
	if balance > 0 && !slices.Contains(filter.StatusCodes, 403) {
		if filter.BalanceMode != service.ErrorRequestsBalanceCollapse {
			visible -= balance
			where += " AND (" + opsUsageBalance403SQL + ") IS NOT TRUE"
		} else if balance > 1 {
			visible -= balance - 1
			query := "SELECT e.id FROM ops_error_logs e " + where + " AND (" + opsUsageBalance403SQL + ") ORDER BY e.created_at DESC, e.id DESC LIMIT 1"
			if err := tx.QueryRowContext(ctx, query, args...).Scan(&representative); err != nil {
				return nil, fmt.Errorf("select usage balance representative: %w", err)
			}
			where += " AND ((" + opsUsageBalance403SQL + ") IS NOT TRUE OR e.id = $" + itoa(len(args)+1) + ")"
			args = append(slices.Clone(args), representative)
		}
	}
	if visible < 0 || visible > int64(math.MaxInt) {
		return nil, fmt.Errorf("usage error count exceeds pagination range")
	}
	result := &service.OpsErrorLogList{Errors: []*service.OpsErrorLog{}, Total: int(visible), Page: page, PageSize: pageSize}
	if int64(page-1) <= (visible-1)/int64(pageSize) && visible > 0 {
		result, err = queryOpsErrorPage(ctx, tx, filter, where, args, page, pageSize, int(visible))
		if err != nil {
			return nil, err
		}
	}
	result.Insights = insights
	if representative != 0 {
		for _, entry := range result.Errors {
			if entry.ID == representative {
				entry.CollapsedCount = balance
				break
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func queryOpsUsageInsights(ctx context.Context, db opsErrorPageQueryer, where string, args []any) (*service.OpsUsageInsights, int64, error) {
	rows, err := db.QueryContext(ctx, opsUsageInsightsSQL(where), args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	insights := service.NewEmptyOpsUsageInsights()
	dimensions := map[int]*[]service.OpsUsageBucket{
		7: &insights.ByErrorType, 11: &insights.ByAccount, 13: &insights.ByGroup, 14: &insights.ByModel,
	}
	sums := make(map[int]int64, len(dimensions))
	var balance int64
	foundTotal := false
	for rows.Next() {
		var mask int
		var bucket service.OpsUsageBucket
		var balanceCount int64
		if err := rows.Scan(&mask, &bucket.Kind, &bucket.Key, &bucket.Label, &bucket.Count, &balanceCount); err != nil {
			return nil, 0, err
		}
		if mask == 15 {
			if foundTotal || bucket.Kind != "total" || bucket.Count < 0 || balanceCount < 0 || balanceCount > bucket.Count {
				return nil, 0, fmt.Errorf("invalid usage insights total")
			}
			foundTotal = true
			insights.RawTotal = bucket.Count
			balance = balanceCount
			continue
		}
		target, validMask := dimensions[mask]
		if !validMask || bucket.Count <= 0 || bucket.Count > math.MaxInt64-sums[mask] {
			return nil, 0, fmt.Errorf("invalid usage insights dimension")
		}
		*target = append(*target, bucket)
		sums[mask] += bucket.Count
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if !foundTotal {
		return nil, 0, fmt.Errorf("missing usage insights total")
	}
	for mask := range dimensions {
		if sums[mask] != insights.RawTotal {
			return nil, 0, fmt.Errorf("usage insights counts do not match total")
		}
	}
	return insights, balance, nil
}
