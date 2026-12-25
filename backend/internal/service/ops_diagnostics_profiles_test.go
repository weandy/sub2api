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

func TestOpsDiagnosticsProfileCoverage(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.ExecContext(ctx, `CREATE TABLE workloads(at,account_tag,model,effort,tier,observed_tier,input,ratio,stream,is_large,requested_effort,output,read,creation,wait_ms,visible_ms,tokens_per_s);`)
	require.NoError(t, err)
	for i := 0; i < 6; i++ {
		_, err = conn.ExecContext(ctx, `INSERT INTO workloads VALUES (?,?,'gpt-5.5','high','default','unknown','1-8k','0',1,0,'high','lt1k','0','unknown',198,?,83)`, i, []byte("sender"), i)
		require.NoError(t, err)
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO workloads VALUES (1,?,'other','low','flex','unknown','1-8k','0',1,0,'low','lt1k','0','unknown',9999,9999,9999)`, []byte("different"))
	require.NoError(t, err)
	data := map[string]any{}
	result := DiagnosticsResult{Start: 1, End: 5, Data: data}
	require.NoError(t, addWorkloads(ctx, conn, &result, []byte("sender"), true))
	require.Empty(t, data)
	result.End = 6
	require.NoError(t, addWorkloads(ctx, conn, &result, []byte("sender"), true))
	raw, err := json.Marshal(data)
	require.NoError(t, err)
	require.Equal(t, int64(5), gjson.GetBytes(raw, "workloads.samples").Int())
	require.Equal(t, "gpt-5.5", gjson.GetBytes(raw, "workloads.groups.0.model").String())
	require.Equal(t, int64(100), gjson.GetBytes(raw, "workloads.groups.0.metrics.wait_header_ms.p95").Int())
	require.Equal(t, int64(80), gjson.GetBytes(raw, "workloads.groups.0.metrics.output_tokens_per_s.p50").Int())
	require.NotContains(t, string(raw), "9999")
	require.NotContains(t, string(raw), "sender")
}

func TestOpsDiagnosticsCurveSummary(t *testing.T) {
	key := uploadTransport{Protocol: "HTTP/2.0", RTT: "lt10", Generation: "v1", Complete: true}
	g := &curveGroup{Transport: key, values: map[string][]int64{}}
	groups := map[uploadTransport]*curveGroup{key: g}
	for i := 0; i < 4; i++ {
		g.observe(uploadMetrics{Curve: map[string]int64{"slow_ms": 1250, "tail_kbps": 257, "gap_lt50": 13}})
	}
	require.Empty(t, curveSummary(groups, true))
	g.observe(uploadMetrics{Curve: map[string]int64{"slow_ms": 1250}})
	out := curveSummary(groups, true)
	require.Len(t, out, 1)
	require.Equal(t, int64(1200), out[0].Metrics["slow_ms"]["p50"])
	require.NotContains(t, out[0].Metrics, "gap_lt50")
	require.NotContains(t, out[0].Metrics, "tail_kbps")
}

func TestRequestDiagExplicitCacheZero(t *testing.T) {
	for _, raw := range []string{`{}`, `{"cached_tokens":null}`, `{"cached_tokens":"bad"}`} {
		u, ok := openAIUsageFromGJSON(gjson.Parse(raw))
		require.True(t, ok)
		require.False(t, u.diagnosticReadZero)
		require.False(t, u.diagnosticWriteZero)
	}
	u, _ := openAIUsageFromGJSON(gjson.Parse(`{"input_tokens":123,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}`))
	require.True(t, u.diagnosticReadZero)
	require.True(t, u.diagnosticWriteZero)
	require.Equal(t, 123, u.billingUsageTokens().InputTokens)
	u, _ = openAIUsageFromGJSON(gjson.Parse(`{"input_tokens":123,"cached_tokens":45,"cache_creation_input_tokens":10}`))
	require.Equal(t, 68, u.billingUsageTokens().InputTokens)
}
