//go:build candysim

package routes

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/Wei-Shaw/sub2api/internal/candy"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

type probeFixture struct{}

func (probeFixture) Resolve(context.Context, int64, candy.ProbeSettings, bool) candy.ProbeRoute {
	return candy.ProbeRoute{Fingerprint: "route", Mapped: "model", Send: func(_ context.Context, id string) (candy.ProbeResult, string) {
		return candy.ProbeResult{Verdict: "wrong", ResponseID: "response-" + id, Answer: "29"}, "request-" + id
	}}
}
func TestCandyProbeHTTPPostgres(t *testing.T) {
	if os.Getenv("CANDY_TEST_PORT") == "" {
		t.Skip("requires a dedicated local PostgreSQL cluster")
	}
	port, err := strconv.Atoi(os.Getenv("CANDY_TEST_PORT"))
	require.NoError(t, err)
	dsn := "host=127.0.0.1 port=" + strconv.Itoa(port) + " user=candy_local sslmode=disable dbname="
	root, err := sql.Open("postgres", dsn+"postgres")
	require.NoError(t, err)
	defer root.Close()
	name := fmt.Sprintf("candy_sim_http_%d", time.Now().UnixNano())
	_, err = root.Exec("CREATE DATABASE " + name)
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn+name)
	require.NoError(t, err)
	defer db.Close()
	for _, file := range []string{"254_candy_offline_observation", "255_candy_simulation", "256_candy_probe", "257_candy_feed", "258_candy_shadow"} {
		ddl, err := os.ReadFile("../../../migrations/" + file + ".sql")
		require.NoError(t, err)
		_, err = db.Exec(string(ddl))
		require.NoError(t, err)
	}
	probes := candy.NewProbes(db, probeFixture{})
	r := gin.New()
	group := r.Group("/api/v1/admin", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
		c.Set("auth_method", service.AuditAuthMethodJWT)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 17})
	})
	h := admin.NewCandyHandler(nil, nil)
	h.Probes = probes
	stepCount := 0
	h.ProbeStepUp = func(c *gin.Context) { stepCount++ }
	registerCandyProbeRoutes(group, &handler.Handlers{Admin: &handler.AdminHandlers{Candy: h}})
	call := func(method, path string, input, output any, status int) {
		raw, err := json.Marshal(input)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/admin/candy/accounts/1/probes"+path, strings.NewReader(string(raw))))
		require.Equal(t, status, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.NotContains(t, w.Body.String(), "sensitive-canary")
		if output != nil {
			envelope := struct {
				Data any `json:"data"`
			}{Data: output}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
		}
	}
	var view candy.ProbeView
	call("GET", "", nil, &view, 200)
	p := view.Policy.Policy
	p.Enabled, p.Manual, p.Auto = true, true, true
	call("PUT", "/policy", p, nil, 200)
	call("PUT", "/policy", p, nil, 409)
	call("POST", "/unfreeze", gin.H{"revision": p.Revision}, nil, 409)
	call("POST", "/unfreeze", gin.H{"revision": p.Revision, "actual": 0}, nil, 400)
	call("POST", "/preview", gin.H{"url": "sensitive-canary"}, nil, 400)
	cfg := view.Defaults
	cfg.Group, cfg.Model, cfg.Binding = 2, "model", "grant"
	cfg.JitterPercent = 31
	call("POST", "/preview", cfg, nil, 400)
	cfg.JitterPercent = 0
	_, err = db.Exec(`INSERT INTO candy_probe_grants VALUES('grant',1,'route','provider','identity','v1',50000,now()+interval '1 day',now()+interval '1 day',false)`)
	require.NoError(t, err)
	cfg.FirstSeconds, cfg.SecondSeconds = 1, 1
	var preview candy.Preflight
	call("POST", "/preview", cfg, &preview, 200)
	var plan candy.ProbePlan
	call("PUT", "/plan", candy.ProbeEdit{Evidence: preview.Evidence, Settings: cfg}, &plan, 200)
	require.Equal(t, preview.Evidence, plan.Evidence)
	var shadow candy.ShadowView
	call("GET", "/shadow?days=7", nil, &shadow, 200)
	require.False(t, shadow.Settings.Enabled)
	shadow.Settings.Enabled = true
	shadow.Settings.Sample = 100
	call("PUT", "/shadow", shadow.Settings, nil, 200)
	call("PUT", "/shadow", shadow.Settings, nil, 409)
	call("GET", "/shadow?days=30&plan=1", nil, &shadow, 200)
	require.True(t, shadow.Settings.Enabled)
	require.EqualValues(t, 1, shadow.Settings.Revision)
	var receipt struct{ ID int64 }
	for range 2 {
		call("POST", "/diagnose", candy.Diagnostic{ID: plan.ID, Revision: 1, Key: "repeat", Evidence: preview.Evidence}, &receipt, 200)
		require.Equal(t, int64(1), receipt.ID)
	}
	call("POST", "/diagnose", gin.H{"actual": 0}, nil, 400)
	stop := probes.Start()
	defer stop()
	require.Eventually(t, func() bool {
		call("GET", "", nil, &view, 200)
		return strings.Contains(string(view.History), `"verdict":"wrong"`)
	}, 6*time.Second, 100*time.Millisecond)
	_, err = db.Exec(`INSERT INTO candy_probe_receipts(issuer,subject_ref,correlation,upstream_hash,bill_ref,purpose,currency,micros,sent_day)
 SELECT issuer,subject_ref,correlation,upstream_hash,'receipt',purpose,'CNY',30000,day FROM candy_probe_attempts WHERE id=1`)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		call("GET", "", nil, &view, 200)
		return strings.Contains(string(view.History), `"actual":30000`)
	}, 5*time.Second, 100*time.Millisecond)
	cfg.Enabled = true
	call("PUT", "/plan", candy.ProbeEdit{Evidence: preview.Evidence, ID: plan.ID, Revision: 1, Settings: cfg}, &plan, 200)
	require.Eventually(t, func() bool {
		call("GET", "?days=7&revision=2&plan=1", nil, &view, 200)
		return view.Plans[0].State.Wrong == 3
	}, 10*time.Second, 150*time.Millisecond)
	call("PUT", "/review", candy.Review{ID: view.Plans[0].State.Event, Version: 1, Label: "supported"}, nil, 200)
	call("POST", "/stop", gin.H{"revision": view.Policy.Revision}, &view, 200)
	require.False(t, view.Policy.Enabled)
	require.Equal(t, int64(2), view.Policy.Epoch)
	require.Greater(t, stepCount, 5)
	require.NotContains(t, string(view.History), candy.Prompt)
	require.NotContains(t, string(view.History), "response_hash")
	t.Log("diagnostic, three wrong, review and stop via admin HTTP OK")

	// With paid probes stopped, exercise the gateway provider, background
	// collector and admin reader together. No transport or slot service exists.
	stop()
	gateway := &service.OpenAIGatewayService{}
	h.Probes = service.ProvideCandyProbes(db, nil, nil, nil, nil, nil, gateway, nil)
	stopCollector := h.Probes.Start()
	defer stopCollector()
	require.Eventually(t, func() bool { return h.Probes.Shadow.Watching(1) }, 8*time.Second, 100*time.Millisecond)
	groupID := int64(2)
	selection := &service.AccountSelectionResult{
		Account: &service.Account{ID: 1, Type: service.AccountTypeOAuth}, Acquired: true,
		ReleaseFunc: func() { t.Fatal("observation released a real slot") },
	}
	result := &service.OpenAIForwardResult{UpstreamEndpoint: "/v1/responses", ReasoningEffort: &cfg.Effort}
	require.Nil(t, gateway.BeginCandyShadow(context.Background(), selection, service.OpenAIAccountScheduleDecision{},
		&groupID, cfg.Model, "responses", nil, false, "upstream-ops/1.0"))
	begin := func(entry, body string) *service.CandyTurn {
		turn := gateway.BeginCandyShadow(context.Background(), selection, service.OpenAIAccountScheduleDecision{},
			&groupID, cfg.Model, entry, []byte(body), false, "client")
		require.NotNil(t, turn)
		return turn
	}
	begin("responses", `{"input":"sensitive-canary"}`).Finish(nil, result, nil)
	begin("responses", `{"previous_response_id":"sensitive-canary"}`).Finish(nil, result, nil)
	begin("ws", "").FinishWS(cfg.Model, result)
	require.Eventually(t, func() bool {
		call("GET", "/shadow?days=1&plan=1", nil, &shadow, 200)
		return shadow.Total == 3
	}, 4*time.Second, 100*time.Millisecond)
	require.EqualValues(t, 2, shadow.Keep)
	require.EqualValues(t, 1, shadow.Unknown)
	require.Zero(t, shadow.Switch)
	require.Contains(t, string(shadow.Items), "websocket")
	require.Contains(t, string(shadow.Items), "bound")
	require.EqualValues(t, 1, selection.Account.ID)
}
