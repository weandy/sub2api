//go:build unit

package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestPersistentProbeRequestValidation(t *testing.T) {
	router := gin.New()
	router.POST("/accounts/:id/persistent-probe", (&AccountHandler{}).PersistentProbe)
	for _, tc := range []struct {
		id, body, reason string
		status           int
	}{
		{"0", "{}", "INVALID_ACCOUNT_ID", 400},
		{"1", "", "INVALID_PROBE_MODEL", 400},
		{"1", "null", "INVALID_PROBE_MODEL", 400},
		{"1", `{"model_id":5}`, "INVALID_PROBE_MODEL", 400},
		{"1", `{"model_id":"foo","url":"x"}`, "INVALID_PROBE_MODEL", 400},
		{"1", `{"model_id":"foo"}{}`, "INVALID_PROBE_MODEL", 400},
		{"1", `{"model_id":"*"}`, "INVALID_PROBE_MODEL", 400},
		{"1", `{"model_id":"` + strings.Repeat("模", 201) + `"}`, "INVALID_PROBE_MODEL", 400},
		{"1", "x" + strings.Repeat(" ", 4096), "PROBE_REQUEST_TOO_LARGE", 413},
		{"1", `{"model_id":"` + strings.Repeat("模", 200) + `"}`, "PERSISTENT_PROBE_UNAVAILABLE", 503},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/accounts/"+tc.id+"/persistent-probe", strings.NewReader(tc.body))
		router.ServeHTTP(rec, req)
		require.Equal(t, tc.status, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), `"reason":"`+tc.reason+`"`)
	}
}
