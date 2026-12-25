package service

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"
)

type uploadTransport struct {
	Protocol   string `json:"protocol"`
	RTT        string `json:"peer_rtt"`
	Generation string `json:"generation"`
	Complete   bool   `json:"complete"`
}

type curveGroup struct {
	Transport uploadTransport             `json:"transport"`
	Samples   int                         `json:"samples"`
	Metrics   map[string]map[string]int64 `json:"metrics"`
	values    map[string][]int64
}

func (g *curveGroup) observe(m uploadMetrics) {
	g.Samples++
	for k, v := range m.Curve {
		g.values[k] = append(g.values[k], v)
	}
	for _, k := range []string{"body_read", "tail_wait_ms", "body_max_gap_ms"} {
		if v, ok := m.Values[k]; ok {
			g.values[k] = append(g.values[k], v)
		}
	}
}

func curveSummary(groups map[uploadTransport]*curveGroup, restricted bool) []*curveGroup {
	var out []*curveGroup
	for _, g := range groups {
		if restricted {
			if g.Samples < 5 {
				continue
			}
			for name := range g.values {
				if strings.HasPrefix(name, "gap_") {
					delete(g.values, name)
				}
			}
		}
		// Timings in ms and speeds in decimal kB/s both use steps of 100.
		g.Metrics = stageDistribution(g.values, restricted)
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b *curveGroup) int {
		x, y := a.Transport, b.Transport
		if x.Complete != y.Complete {
			if x.Complete {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(x.Generation, y.Generation), cmp.Compare(x.Protocol, y.Protocol), cmp.Compare(x.RTT, y.RTT))
	})
	return out
}

type workloadKey struct {
	Model        string `json:"model"`
	Effort       string `json:"effort"`
	Tier         string `json:"tier"`
	ObservedTier string `json:"observed_tier"`
	Input        string `json:"input"`
	Ratio        string `json:"ratio"`
	Stream       bool   `json:"stream"`
	Large        bool   `json:"large"`
}

type workloadGroup struct {
	workloadKey
	Samples int                         `json:"samples"`
	Metrics map[string]map[string]int64 `json:"metrics"`
	values  map[string][]int64
}

// The caller supplies a scoped account tag or requests a full-admin baseline.
// Reading prevalidated columns avoids decoding the entire lifecycle JSON again.
func addWorkloads(ctx context.Context, conn *sql.Conn, result *DiagnosticsResult, account []byte, restricted bool) error {
	var exists bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='workloads')").Scan(&exists); err != nil || !exists {
		return err
	}
	query := `SELECT model,effort,tier,observed_tier,input,ratio,stream,is_large,requested_effort,output,read,creation,
		wait_ms,visible_ms,tokens_per_s FROM workloads WHERE at>=? AND at<?`
	args := []any{result.Start, result.End}
	if account != nil {
		query += " AND account_tag=?"
		args = append(args, account)
	}
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	buckets := map[string]map[string]int{"requested_effort": {}, "output": {}, "read": {}, "creation": {}}
	index := map[workloadKey]*workloadGroup{}
	var groups []*workloadGroup
	var samples int
	for rows.Next() {
		var k workloadKey
		var requested, output, read, creation string
		var wait int64
		var visible, rate sql.NullInt64
		if err := rows.Scan(&k.Model, &k.Effort, &k.Tier, &k.ObservedTier, &k.Input, &k.Ratio, &k.Stream, &k.Large,
			&requested, &output, &read, &creation, &wait, &visible, &rate); err != nil {
			return err
		}
		samples++
		buckets["requested_effort"][requested]++
		buckets["output"][output]++
		buckets["read"][read]++
		buckets["creation"][creation]++
		g := index[k]
		if g == nil {
			g = &workloadGroup{workloadKey: k, values: map[string][]int64{}}
			index[k] = g
			groups = append(groups, g)
		}
		g.Samples++
		g.values["wait_header_ms"] = append(g.values["wait_header_ms"], wait)
		if visible.Valid {
			g.values["send_to_visible_ms"] = append(g.values["send_to_visible_ms"], visible.Int64)
		}
		if rate.Valid {
			g.values["output_tokens_per_s"] = append(g.values["output_tokens_per_s"], rate.Int64)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if samples == 0 || restricted && samples < 5 {
		return nil
	}
	if restricted {
		for _, counts := range buckets {
			for value, n := range counts {
				if n < 5 {
					delete(counts, value)
				}
			}
		}
		groups = slices.DeleteFunc(groups, func(g *workloadGroup) bool { return g.Samples < 5 })
	}
	slices.SortStableFunc(groups, func(a, b *workloadGroup) int { return cmp.Compare(b.Samples, a.Samples) })
	truncated := len(groups) > 32
	groups = groups[:min(32, len(groups))]
	for _, g := range groups {
		g.Metrics = stageDistribution(g.values, restricted)
	}
	result.Data.(map[string]any)["workloads"] = map[string]any{"samples": samples, "buckets": buckets, "groups": groups, "truncated": truncated}
	return nil
}
