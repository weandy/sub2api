//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type opsUsageInsightsCapture struct {
	service.OpsRepository
	filter *service.OpsErrorLogFilter
}

func (r *opsUsageInsightsCapture) ListErrorLogs(_ context.Context, filter *service.OpsErrorLogFilter) (*service.OpsErrorLogList, error) {
	r.filter = filter
	out := &service.OpsErrorLogList{Errors: []*service.OpsErrorLog{}, Page: filter.Page, PageSize: filter.PageSize}
	if filter.UsageInsights {
		out.Insights = service.NewEmptyOpsUsageInsights()
	}
	return out, nil
}

func TestOpsUsageInsightsOptInHandler(t *testing.T) {
	repo := &opsUsageInsightsCapture{}
	cfg := &config.Config{Ops: config.OpsConfig{Enabled: true}}
	svc := service.NewOpsService(repo, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	handler := NewOpsHandler(svc)
	router := gin.New()
	router.GET("/errors", handler.GetErrorLogs)
	router.GET("/request-errors", handler.ListRequestErrors)
	for _, tc := range []struct {
		path     string
		code     int
		insights bool
	}{
		{"/errors", 200, false},
		{"/errors?usage_insights=false", 200, false},
		{"/errors?usage_insights=%20true%20&page=3&page_size=2&view=all&status_codes=403,429", 200, true},
		{"/errors?usage_insights=TRUE", 400, false},
		{"/errors?usage_insights=true&start_time=2026-01-01T00:00:00Z&end_time=2026-03-01T00:00:00Z", 400, false},
		{"/request-errors?usage_insights=true", 200, false},
	} {
		repo.filter = nil
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		require.Equal(t, tc.code, rec.Code, tc.path)
		if tc.code != 200 {
			require.Nil(t, repo.filter)
			continue
		}
		var env struct{ Data map[string]json.RawMessage }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
		if !tc.insights {
			require.NotContains(t, env.Data, "insights")
			require.False(t, repo.filter.UsageInsights)
			continue
		}
		require.Equal(t, []int{403, 429}, repo.filter.StatusCodes)
		require.Equal(t, "hide", repo.filter.BalanceMode)
		require.JSONEq(t, `{"raw_total":0,"by_error_type":[],"by_account":[],"by_group":[],"by_model":[]}`, string(env.Data["insights"]))
		require.Equal(t, "1", string(env.Data["pages"]))
		require.Equal(t, "3", string(env.Data["page"]))
	}
	cfg.Ops.Enabled = false
	repo.filter = nil
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/errors?usage_insights=true", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Nil(t, repo.filter)
}
