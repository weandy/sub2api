//go:build unit

package admin

import (
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsDiagnosticsQuery(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	h := &OpsHandler{opsService: &service.OpsService{}}
	for _, tc := range []struct {
		view, params string
		status       int
	}{
		{"overview", "time_range=7d&timezone=Asia%2FShanghai", 503},
		{"overview", "time_range=30d", 400},
		{"overview", "user_id=1", 400},
		{"overview", "start_time=2026-12-01T00:00:00Z&end_time=2026-12-10T00:00:00Z", 400},
		{"upstreams", "account_id=1&account_id=2", 400},
		{"users", "user_id=0", 400},
		{"users", "user_id=123", 503},
		{"sources", "host=api.example", 503},
		{"sources", "host=ai.example&host=api.example", 400},
		{"sources", "host=https://api.example", 400},
		{"access-log", "user_id=28", 503},
		{"access-log", "user_id=0", 400},
		{"access-log", "ip=192.0.2.1", 400},
		{"access-log", "status=2xx&traffic=ai&region=CN&isp=Example&asn=123&path=/v1/chat", 503},
		{"access-log", "path=/api?key=123", 400},
		{"access-log", "asn=4294967296", 400},
		{"access-log", "status=5x", 400},
		{"access-log", "isp=a%0Ab", 400},
		{"access-log", "before=-1", 400},
		{"access-log", "before=1&time_range=24h", 400},
		{"access-log", "time_range=60d", 400},
		{"access-log", "origin=unknown&traffic=business&time_range=30d", 503},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/?"+tc.params, nil)
		h.RequestDiagnostics(tc.view)(c)
		require.Equal(t, tc.status, w.Code, tc.params)
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	}
}
