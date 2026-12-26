//go:build unit

package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptrace"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requestdiag"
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

func TestOpsDiagnosticsWaitFactors(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.ExecContext(ctx, `
        CREATE TABLE probes(at,event_tag);
        CREATE TABLE workloads(at,event_tag,account_tag,is_large);
        CREATE TABLE transfers(at,event_tag,phases);
        INSERT INTO workloads VALUES (1,1,x'01',1),(1,2,x'01',1),(1,3,x'01',0),
            (1,4,x'02',1),(2,5,x'01',1),(1,6,x'01',0);
        INSERT INTO probes VALUES (1,2);
        INSERT INTO transfers SELECT at,event_tag,'{"wait_byte":0}' FROM workloads WHERE event_tag!=3;
        INSERT INTO transfers VALUES (1,3,'{"wait_header":500}');`)
	require.NoError(t, err)
	active, err := businessViews(ctx, conn)
	require.NoError(t, err)
	require.True(t, active)
	result := DiagnosticsResult{Start: 1, End: 2, Data: map[string]any{}}
	require.NoError(t, addWaitFactors(ctx, conn, &result, nil))
	require.Empty(t, result.Data)
	_, err = conn.ExecContext(ctx, `CREATE TABLE wait_factors(at,event_tag,uncached,active,capacity,previous_ms,growth_bytes,repeated_bp);
        INSERT INTO wait_factors VALUES (1,1,0,5,10,101,0,9000),(1,2,88,9,10,0,-1,0),
            (1,3,12,1,1,0,5,10),(1,4,8000,1,20,NULL,NULL,NULL),(2,6,1,5,10,0,0,0);`)
	require.NoError(t, err)
	require.NoError(t, addWaitFactors(ctx, conn, &result, []byte{1}))
	raw, err := json.Marshal(result.Data)
	require.NoError(t, err)
	for key, want := range map[string]int64{
		"large.samples": 1, "all.samples": 2,
		"large.groups.uncached.0.metrics.wait_ms.n":   1,
		"all.groups.occupancy.1.metrics.value.p50":    5000,
		"large.groups.active.2.metrics.value.p50":     5,
		"large.groups.repeat.3.metrics.change_ms.p50": -101,
		"all.groups.growth.1.metrics.wait_ms.n":       1,
	} {
		require.Equal(t, want, gjson.GetBytes(raw, "wait_factors."+key).Int(), key)
	}
	require.False(t, gjson.GetBytes(raw, "wait_factors.all.groups.uncached.1.metrics.wait_ms").Exists())
	require.NoError(t, addWaitFactors(ctx, conn, &result, nil))
	raw, err = json.Marshal(result.Data)
	require.NoError(t, err)
	require.EqualValues(t, 2, gjson.GetBytes(raw, "wait_factors.large.samples").Int())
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

func TestRequestDiagNormalizedWaitPair(t *testing.T) {
	turn := func(effort, tier string) *requestdiag.SessionObservation {
		ctx, d := requestdiag.Begin(context.Background(), "identity", false, 0)
		body := []byte(`{"reasoning":{"effort":"` + effort + `"}}`)
		d.Decoded(len(body))
		d.AuditInput(len(body), false)
		d.TagSession(11, 22, t.Name())
		d.ScopeKey(33)
		req, err := http.NewRequestWithContext(ctx, "POST", "https://example.invalid/responses", nil)
		require.NoError(t, err)
		req, done := requestdiag.TraceHTTP(requestdiag.UpstreamForAccount(req, 44))
		hooks := httptrace.ContextClientTrace(req.Context())
		hooks.GotConn(httptrace.GotConnInfo{})
		hooks.WroteRequest(httptrace.WroteRequestInfo{})
		hooks.GotFirstResponseByte()
		done(&http.Response{StatusCode: 200})
		result := OpenAIForwardResult{
			Model: "gpt-5.5", UpstreamResponseModel: "gpt-5.5",
			RequestedReasoningEffort:    CanonicalRequestedReasoningEffort(body),
			ReasoningEffort:             extractOpenAIReasoningEffortFromBody(body, "gpt-5.5"),
			UpstreamResponseServiceTier: normalizeObservedOpenAIServiceTier(tier),
			Usage:                       OpenAIUsage{InputTokens: 100, CacheReadInputTokens: 80}, diagnosticComplete: true,
		}
		result.RecordDiagnosticWorkload(d, 44)
		report, _ := d.FinishForAccount(200, false, 44)
		require.NotNil(t, report.Session)
		return report.Session
	}
	turn("high", "default")
	require.NotNil(t, turn("high", "default").PreviousWaitMS)
	turn("unknown-a", "default")
	require.Nil(t, turn("unknown-b", "default").PreviousWaitMS)
	turn("high", "unknown-a")
	require.Nil(t, turn("high", "unknown-b").PreviousWaitMS)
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
