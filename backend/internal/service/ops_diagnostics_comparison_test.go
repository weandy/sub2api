//go:build unit

package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpsDiagnosticsWaitDetails(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.ExecContext(ctx, `
	CREATE TABLE workloads(at,event_tag,account_tag,is_large);
	INSERT INTO workloads VALUES (1,1,'acct',0),(2,2,'acct',1),(3,3,'acct',0),(4,4,'acct',1),
	(5,5,'acct',1),(6,6,'acct',1),(7,7,'acct',1),(8,8,'acct',1),(9,9,'other',1),(10,10,'acct',1);
	UPDATE workloads SET account_tag=CAST(account_tag AS BLOB);
	CREATE TABLE probes(at,event_tag);
	INSERT INTO probes VALUES(7,7);
	CREATE TABLE wait_details AS SELECT at,event_tag,100 AS input_tokens,'private' AS comparison_tag,
	'{"visible":10000,"heartbeat":0,"max_gap_ms":8000,"after":"progress","heartbeats":2,"secret":3}' AS startup FROM workloads;
	UPDATE wait_details SET comparison_tag='changed' WHERE at=4;
	CREATE TABLE wait_factors AS SELECT at,event_tag,0 AS uncached FROM workloads;
	UPDATE wait_factors SET uncached=NULL WHERE at=5;
	CREATE TABLE transfers AS SELECT at,event_tag,CASE WHEN is_large THEN '{"wait_byte":20}' ELSE '{"wait_byte":30}' END AS phases FROM workloads;
	CREATE TABLE uploads AS SELECT at,event_tag,'user' AS user_tag FROM workloads;
	UPDATE uploads SET user_tag=NULL WHERE at=8;
	CREATE TABLE network AS SELECT at,event_tag,'HTTP/1.1' AS protocol FROM workloads;
	UPDATE network SET protocol='HTTP/2.0' WHERE at=6;
	CREATE TABLE observations AS SELECT at,event_tag,'cloudflare' AS cdn,'HKG' AS node,
	10000000+is_large AS bytes FROM workloads;
	CREATE TABLE large AS SELECT at,event_tag,200 AS status,'' AS edge,NULL AS user_tag,NULL AS account_tag,
	'{}' AS data,0 AS speed_band FROM workloads WHERE is_large;
	CREATE TABLE upload_links AS SELECT at,event_tag,'{"stalls":[]}' AS detail FROM workloads;
	UPDATE upload_links SET detail=NULL WHERE at=2;`)
	require.NoError(t, err)
	_, err = businessViews(ctx, conn)
	require.NoError(t, err)
	result := DiagnosticsResult{Start: 1, End: 10, Data: map[string]any{}}
	scopes := map[string]*waitScope{"all": newWaitScope(), "large": newWaitScope()}
	require.NoError(t, addWaitDetails(ctx, conn, &result, []byte("acct"), scopes))
	raw, err := json.Marshal(scopes)
	require.NoError(t, err)
	for key, n := range map[string]int64{"all.startup.samples": 7, "large.startup.samples": 5,
		"large.startup.long_gaps_after.progress": 5, "large.startup.metrics.heartbeat.n": 5,
		"large.size_pairs.pairs": 1, "large.size_pairs.metrics.change_ms.p50": -10, "large.size_pairs.users": 1} {
		require.Equal(t, n, gjson.GetBytes(raw, key).Int(), key)
	}
	require.NotContains(t, string(raw), "private")
	require.NotContains(t, string(raw), "secret")
	require.NoError(t, addStallPatterns(ctx, conn, &result))
	require.Equal(t, stallPatterns{Requests: 5, Missing: 1, None: 4}, result.Data.(map[string]any)["http11_stalls"])
}

func TestOpsDiagnosticsSizeMatcher(t *testing.T) {
	for _, tc := range []struct {
		at, total, uncached int64
		want                int
	}{
		{1800, 110, 13, 1}, {1801, 110, 13, 0}, {1800, 111, 13, 0}, {1800, 110, 14, 0}, {0, 100, 0, 0},
	} {
		m := sizeMatcher{users: map[string]bool{}, values: map[string][]int64{}}
		m.record("u", sizeSample{0, 11000000, 100, 10, 500})
		m.record("u", sizeSample{tc.at, 10000000, tc.total, tc.uncached, 100})
		m.record("u", sizeSample{tc.at + 1, 10000000, tc.total, tc.uncached, 100})
		require.Equal(t, tc.want, m.Pairs)
		require.Equal(t, tc.want, m.Slower)
	}
}

func TestOpsDiagnosticsStallPatterns(t *testing.T) {
	var stats stallPatterns
	add := func(offsets, durations []int64) {
		var o uploadObservation
		for i, ms := range durations {
			var s stallObservation
			s.OffsetMS, s.DurationMS = offsets[i], ms
			o.Stalls = append(o.Stalls, s)
		}
		stats.observe(o)
	}
	add([]int64{2890, 6249, 11055, 15739}, []int64{1218, 2531, 2473, 2434})
	add([]int64{0, 6000, 12000, 18000}, []int64{4800, 4800, 4800, 4800})
	add([]int64{0, 6000, 12000, 18000}, []int64{1100, 3100, 1600, 3400})
	add([]int64{0, 3000, 10500, 26000}, []int64{1100, 3100, 1600, 3400})
	add([]int64{0, 3000}, []int64{2400, 2400})
	stats.observe(uploadObservation{Omitted: 2})
	require.Equal(t, stallPatterns{Repeated: 1, Both: 1, Periodic: 1, Irregular: 1, Short: 1, Truncated: 1}, stats)
}
