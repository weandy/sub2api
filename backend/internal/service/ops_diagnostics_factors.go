package service

import (
	"context"
	"database/sql"
	"sort"
)

// Inclusive lower bounds. Keep the numeric bucket keys stable across locales.
var waitBounds = map[string][]int64{
	"uncached":  {0, 1, 1000, 8000, 32000},
	"active":    {1, 2, 5, 10},
	"occupancy": {0, 5000, 8000, 10000},
	"growth":    {-1 << 31, 0, 1, 1000000, 5000000},
	"repeat":    {0, 1, 5000, 9000},
}

type waitGroup struct {
	From    int64                       `json:"from"`
	Metrics map[string]map[string]int64 `json:"metrics"`
	values  map[string][]int64
}

type waitScope struct {
	Startup *startupStats           `json:"startup,omitempty"`
	Pairs   *sizeComparison         `json:"size_pairs,omitempty"`
	Samples int                     `json:"samples"`
	Groups  map[string][]*waitGroup `json:"groups"`
}

func newWaitScope() *waitScope {
	scope := &waitScope{Groups: make(map[string][]*waitGroup)}
	for name, bounds := range waitBounds {
		for _, lower := range bounds {
			group := &waitGroup{From: lower, values: make(map[string][]int64)}
			scope.Groups[name] = append(scope.Groups[name], group)
		}
	}
	return scope
}

func (s *waitScope) record(name string, value, wait int64, previous sql.NullInt64) {
	bounds := waitBounds[name]
	i := sort.Search(len(bounds), func(i int) bool { return bounds[i] > value })
	if i == 0 {
		return
	}
	v := s.Groups[name][i-1].values
	v["value"] = append(v["value"], value)
	v["wait_ms"] = append(v["wait_ms"], wait)
	if previous.Valid {
		v["change_ms"] = append(v["change_ms"], wait-previous.Int64)
	}
}

// workloads is the probe-filtered temporary view. Require the same ingress
// and timestamp throughout, including for account-specific queries.
func addWaitFactors(ctx context.Context, conn *sql.Conn, result *DiagnosticsResult, account []byte) error {
	var available bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='wait_factors')").Scan(&available); err != nil || !available {
		return err
	}
	query := `SELECT w.is_large,json_extract(t.phases,'$.wait_byte'),
        f.uncached,f.active,f.capacity,f.previous_ms,f.growth_bytes,f.repeated_bp
        FROM workloads w JOIN transfers t USING(event_tag,at)
        LEFT JOIN wait_factors f USING(event_tag,at)
        WHERE w.at>=? AND w.at<? AND json_type(t.phases,'$.wait_byte')='integer'`
	args := []any{result.Start, result.End}
	if account != nil {
		query += " AND w.account_tag=?"
		args = append(args, account)
	}
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	scopes := map[string]*waitScope{"all": newWaitScope(), "large": newWaitScope()}
	for rows.Next() {
		var large bool
		var wait int64
		var uncached, active, capacity, previous, growth, repeat sql.NullInt64
		if err := rows.Scan(&large, &wait, &uncached, &active, &capacity, &previous, &growth, &repeat); err != nil {
			return err
		}
		for name, scope := range scopes {
			if name == "large" && !large {
				continue
			}
			scope.Samples++
			if uncached.Valid {
				scope.record("uncached", uncached.Int64, wait, previous)
			}
			if active.Valid && capacity.Valid && capacity.Int64 > 0 {
				scope.record("active", active.Int64, wait, previous)
				scope.record("occupancy", active.Int64*10000/capacity.Int64, wait, previous)
			}
			if previous.Valid && growth.Valid {
				scope.record("growth", growth.Int64, wait, previous)
				if repeat.Valid {
					scope.record("repeat", repeat.Int64, wait, previous)
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, scope := range scopes {
		for _, groups := range scope.Groups {
			for _, group := range groups {
				group.Metrics = stageDistribution(group.values, false)
				group.values = nil
			}
		}
	}
	result.Data.(map[string]any)["wait_factors"] = scopes
	return addWaitDetails(ctx, conn, result, account, scopes)
}
