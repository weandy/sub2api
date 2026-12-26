package admin

import (
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

var accessStatus = regexp.MustCompile(`^[1-5]([0-9]{2}|xx)$`)
var accessPath = regexp.MustCompile(`^/[a-zA-Z0-9_./:*-]{0,159}$`)
var accessCursor = regexp.MustCompile(`^[0-9a-f]{32}\.[1-9][0-9]{0,18}$`)
var endpointHost = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

func validAccessText(value string) bool {
	return utf8.ValidString(value) && len(value) <= 256 && strings.TrimSpace(value) != "" && strings.IndexFunc(value, unicode.IsControl) < 0
}

func parseAccessFilter(filter *service.AccessFilter, key, value string) bool {
	switch key {
	case "traffic":
		filter.Traffic = value
		return slices.Contains([]string{"business", "ai", "user", "admin", "system", "automation", "all"}, value)
	case "origin":
		filter.Origin = value
		return slices.Contains([]string{"cloudflare", "dooki", "direct", "unknown"}, value)
	case "size":
		filter.Size = value
		return slices.Contains([]string{"0", "0-1MB", "1-5MB", "5-10MB", ">10MB", "unknown"}, value)
	case "path":
		filter.Path = value
		return accessPath.MatchString(value)
	case "status":
		filter.Status = value
		return accessStatus.MatchString(value)
	case "region":
		filter.Region = strings.TrimSpace(value)
		return validAccessText(value)
	case "isp":
		filter.ISP = strings.TrimSpace(value)
		return validAccessText(value)
	case "asn":
		asn, err := strconv.ParseUint(value, 10, 32)
		filter.ASN = int64(asn)
		return err == nil && asn > 0
	case "user_id":
		uid, err := strconv.ParseInt(value, 10, 64)
		filter.UserID = uid
		return err == nil && uid > 0
	}
	return false
}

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
		if view == "access-log" {
			limit = 30 * 24 * time.Hour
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
		var filter service.AccessFilter
		if ips := c.Request.Header.Values("X-Access-Filter-IP"); len(ips) > 0 {
			ip, parseErr := netip.ParseAddr(strings.TrimSpace(ips[0]))
			if view != "access-log" || len(ips) != 1 || parseErr != nil || ip.Zone() != "" {
				response.BadRequest(c, "Invalid visitor IP filter")
				return
			}
			filter.IP = ip.Unmap().String()
		}
		for key, values := range c.Request.URL.Query() {
			if len(values) != 1 {
				response.BadRequest(c, "Duplicate diagnostics filter")
				return
			}
			value := values[0]
			if key == "host" && (view == "sources" || view == "user-sources" || view == "access-log") && len(value) <= 253 && endpointHost.MatchString(value) {
				filter.Host = value
				continue
			}
			if view == "access-log" {
				if key == "before" && accessCursor.MatchString(value) && c.Query("start_time") != "" && c.Query("end_time") != "" {
					filter.Before = value
					continue
				}
				if parseAccessFilter(&filter, key, value) {
					continue
				}
			}
			switch key {
			case "time_range", "start_time", "end_time", "timezone", param:
				if key != "" {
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
		if filter.Host != "" {
			scope["host"] = filter.Host
		}
		if view == "access-log" {
			scope["filter_ip"], scope["user_id"] = filter.IP != "", filter.UserID
			scope["status"], scope["asn"], scope["filter_path"] = filter.Status, filter.ASN, filter.Path != ""
			scope["origin"], scope["traffic"], scope["size"], scope["before"] = filter.Origin, filter.Traffic, filter.Size, filter.Before
		}
		c.Set("diagnostics_audit_scope", scope)
		data, err := h.opsService.RequestDiagnostics(c.Request.Context(), view, start, end, target, relative, filter)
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
