package admin

import (
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

// Each view is bound to a literal route so the Admin Key catalog can grant
// one projection without authorizing any of the others.
func (h *OpsHandler) RequestDiagnostics(view string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "private, no-store")
		if h.opsService == nil {
			response.Error(c, http.StatusServiceUnavailable, "Ops service not available")
			return
		}
		if err := h.opsService.RequireMonitoringEnabled(c.Request.Context()); err != nil {
			response.ErrorFrom(c, err)
			return
		}
		limit := 7 * 24 * time.Hour
		if view == "sources" || view == "user-sources" {
			limit = 60 * 24 * time.Hour
		}
		relative := c.Query("start_time") == "" && c.Query("end_time") == ""
		sixtyDays := relative && limit == 60*24*time.Hour && c.Query("time_range") == "60d"
		if v := c.Query("time_range"); v != "" && !sixtyDays {
			if duration, ok := parseOpsDuration(v); !ok || duration > limit {
				response.BadRequest(c, "Invalid diagnostics time range")
				return
			}
		}
		start, end, err := parseOpsTimeRange(c, "24h")
		if sixtyDays {
			start = end.Add(-limit)
		}
		if err != nil || !start.Before(end) || end.Sub(start) > limit {
			response.BadRequest(c, "Invalid diagnostics window")
			return
		}
		var target int64
		param := map[string]string{"users": "user_id", "user-sources": "user_id", "upstreams": "account_id"}[view]
		if param != "" {
			target, err = strconv.ParseInt(c.Query(param), 10, 64)
			if err != nil || target <= 0 {
				response.BadRequest(c, "Invalid "+param)
				return
			}
		}
		for key, values := range c.Request.URL.Query() {
			switch key {
			case "time_range", "start_time", "end_time", "timezone", param:
				if key != "" && len(values) == 1 {
					continue
				}
			}
			response.BadRequest(c, "Unsupported diagnostics filter")
			return
		}
		scope := map[string]any{"start": start.Unix(), "end": end.Unix(), "relative": relative}
		if target > 0 {
			scope[param] = target
		}
		c.Set("diagnostics_audit_scope", scope)
		data, err := h.opsService.RequestDiagnostics(c.Request.Context(), view, start, end, target, relative)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		scope["start"], scope["end"] = data.Start, data.End
		if summary, ok := data.Data.(map[string]any); ok && view == "users" {
			if previous, ok := summary["previous_start"].(int64); ok {
				scope["previous_start"] = previous
			}
		}
		response.Success(c, data)
	}
}
