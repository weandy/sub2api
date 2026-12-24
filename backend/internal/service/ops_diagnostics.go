package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	_ "modernc.org/sqlite"
)

type DiagnosticsResult struct {
	Start       int64 `json:"start"`
	End         int64 `json:"end"`
	Since       int64 `json:"since"`
	Until       int64 `json:"until"`
	ParseErrors int   `json:"parse_errors,omitempty"`
	Partial     bool  `json:"partial"`
	Outside     bool  `json:"outside"`
	Data        any   `json:"data"`
}

type uploadMetrics struct {
	Complete *bool             `json:"complete"`
	Ratio    *float64          `json:"body_completion_ratio"`
	Shape    map[string]string `json:"shape"`
	Values   map[string]int64  `json:"-"`
}

var diagnosticStages = []string{
	"body_read", "body_1mb", "body_5mb", "body_10mb", "body_15mb", "body_20mb",
	"auth", "body_decode", "body_parse", "security_audit", "scheduler", "user_wait", "account_wait",
	"write", "wait_header", "output", "body_max_gap_ms", "tail_wait_ms",
	"body_stall_1s_count", "body_stall_5s_count", "body_stall_10s_count", "sends",
}

func (m *uploadMetrics) decode(raw []byte) error {
	if raw == nil {
		return nil
	}
	if err := json.Unmarshal(raw, m); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	m.Values = make(map[string]int64)
	for _, name := range diagnosticStages {
		if v, ok := fields[name]; ok && string(v) != "null" {
			var ms int64
			if err := json.Unmarshal(v, &ms); err != nil {
				return err
			}
			m.Values[name] = ms
		}
	}
	return nil
}

type uploadTotals struct {
	Requests   int `json:"requests"`
	Success    int `json:"success"`
	Matched    int `json:"matched"`
	Complete   int `json:"complete"`
	Incomplete int `json:"incomplete"`
	Timed      int `json:"timed"`
	Slow30     int `json:"ge_30s"`
	Slow60     int `json:"ge_60s"`
	Slow120    int `json:"ge_120s"`
	Stalled    int `json:"gap_ge_5s"`
}

func (s *uploadTotals) count(status int, m uploadMetrics) {
	s.Requests++
	if status == 200 {
		s.Success++
	}
	if m.Values == nil {
		return
	}
	s.Matched++
	if m.Complete == nil {
		return
	}
	if !*m.Complete {
		s.Incomplete++
		return
	}
	s.Complete++
	elapsed, ok := m.Values["body_read"]
	if status != 200 || !ok {
		return
	}
	s.Timed++
	if elapsed >= 30000 {
		s.Slow30++
	}
	if elapsed >= 60000 {
		s.Slow60++
	}
	if elapsed >= 120000 {
		s.Slow120++
	}
	if m.Values["body_max_gap_ms"] >= 5000 {
		s.Stalled++
	}
}

func (s *OpsService) RequestDiagnostics(ctx context.Context, view string, start, end time.Time, target int64, relative bool) (*DiagnosticsResult, error) {
	if err := s.RequireMonitoringEnabled(ctx); err != nil {
		return nil, err
	}
	if !start.Before(end) || end.Sub(start) > 7*24*time.Hour {
		return nil, infraerrors.BadRequest("DIAGNOSTICS_RANGE", "Invalid diagnostics window")
	}
	if p := adminaccess.RestrictedFromContext(ctx); p != nil && !adminaccess.RouteAllowed(p.Policy, "GET", "/api/v1/admin/ops/diagnostics/"+view) {
		return nil, infraerrors.Forbidden("DIAGNOSTICS_FORBIDDEN", "Diagnostics permission required")
	}
	if view == "upstreams" {
		if err := scopedAccountIDAccess(ctx, s.accountRepo, target, "accounts.diagnostics.read", true); err != nil {
			return nil, err
		}
	}
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		dir = "/app/data"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result, err := readDiagnostics(ctx, filepath.Join(dir, "responses-diagnostics.sqlite"), view, start.Unix(), end.Unix(), target, relative)
	if err != nil {
		return nil, infraerrors.ServiceUnavailable("DIAGNOSTICS_UNAVAILABLE", "Responses diagnostics snapshot unavailable")
	}
	return result, nil
}

// The collector publishes by atomic rename. Use a single connection per view
// so the salt, counts and samples all come from the same immutable snapshot.
func readDiagnostics(ctx context.Context, path, view string, start, end, target int64, relative bool) (*DiagnosticsResult, error) {
	path = filepath.ToSlash(path)
	if filepath.VolumeName(path) != "" {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var result DiagnosticsResult
	var salt []byte
	if err = conn.QueryRowContext(ctx, "SELECT start,until,salt,parse_errors FROM metadata").Scan(&result.Since, &result.Until, &salt, &result.ParseErrors); err != nil {
		return nil, err
	}
	restricted := adminaccess.RestrictedFromContext(ctx) != nil && view != "requests"
	if relative {
		duration := end - start
		end = result.Until
		if restricted {
			end -= end % 300
		}
		start = end - duration
	} else if restricted {
		// Only whole five-minute buckets are available to summary readers.
		start = (start + 299) / 300 * 300
		end = end / 300 * 300
	}
	result.Start, result.End = start, min(end, result.Until)
	if result.Start < result.Since {
		result.Start = result.Since
	}
	result.Outside = result.End <= result.Start
	result.Partial = start < result.Since || end > result.Until
	if result.Outside {
		result.Start, result.End = 0, 0
	}
	if view != "overview" {
		result.ParseErrors = 0
	}
	if view == "body-sizes" || view == "overview" {
		sizes := map[string]int{}
		rows, err := conn.QueryContext(ctx, "SELECT size,sum(requests) FROM traffic WHERE at>=? AND at<? GROUP BY size", start, end)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var size string
			var n int
			if err = rows.Scan(&size, &n); err != nil {
				return nil, err
			}
			sizes[size] = n
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if view == "body-sizes" {
			result.Data = sizes
			return &result, nil
		}
		result.Data = sizes
	}
	query := "SELECT at,edge,status,user_tag,data FROM large WHERE at>=? AND at<?"
	args := []any{start, end}
	if view == "requests" {
		query += " AND status IS NOT NULL"
	}
	if view == "users" || view == "upstreams" {
		if target <= 0 {
			return nil, errors.New("missing diagnostics scope")
		}
		kind := "user"
		if view == "upstreams" {
			kind = "account"
		}
		mac := hmac.New(sha256.New, salt)
		mac.Write([]byte(kind + ":" + strconv.FormatInt(target, 10)))
		query += " AND " + kind + "_tag=?"
		args = append(args, mac.Sum(nil))
	}
	query += " ORDER BY at DESC, rowid DESC"
	if view == "requests" {
		query += " LIMIT 100"
	}
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result.Data, err = projectDiagnostics(rows, view, result.Data, restricted)
	return &result, err
}

func projectDiagnostics(rows *sql.Rows, view string, sizes any, restricted bool) (any, error) {
	var totals uploadTotals
	var unmatched, tagged int
	users, slowUsers := map[string]bool{}, map[string]bool{}
	nodes := map[string]*uploadTotals{}
	hours := map[int64]*uploadTotals{}
	stages := map[string][]int64{}
	failures := map[string]int{}
	shapes := map[string]map[string]int{}
	details := make([]map[string]any, 0)
	for rows.Next() {
		var at int64
		var status sql.NullInt64
		var node sql.NullString
		var user, raw []byte
		if err := rows.Scan(&at, &node, &status, &user, &raw); err != nil {
			return nil, err
		}
		if !status.Valid {
			unmatched++
			continue
		}
		var m uploadMetrics
		if err := m.decode(raw); err != nil {
			return nil, err
		}
		code := int(status.Int64)
		totals.count(code, m)
		switch view {
		case "requests":
			details = append(details, map[string]any{"at": at, "status": code, "complete": m.Complete, "ratio": m.Ratio, "metrics": m.Values})
		case "edges":
			name := node.String
			if name == "" {
				name = "unmarked"
			}
			if nodes[name] == nil {
				nodes[name] = &uploadTotals{}
			}
			nodes[name].count(code, m)
		case "failures":
			if code != 200 {
				phase := "unknown"
				switch {
				case m.Complete == nil:
				case !*m.Complete:
					phase = "incomplete"
				case code == 499:
					phase = "disconnected_after_upload"
				default:
					phase = "after_upload"
				}
				failures[phase]++
				failures[strconv.Itoa(code)]++
			}
		case "shapes":
			for name, bucket := range m.Shape {
				if shapes[name] == nil {
					shapes[name] = map[string]int{}
				}
				shapes[name][bucket]++
			}
		case "overview":
			hour := at - at%3600
			if hours[hour] == nil {
				hours[hour] = &uploadTotals{}
			}
			hours[hour].count(code, m)
			if user != nil {
				tagged++
				users[string(user)] = true
				if code == 200 && m.Complete != nil && *m.Complete && m.Values["body_read"] >= 60000 {
					slowUsers[string(user)] = true
				}
			}
		}
		if (view == "stages" || view == "users" || view == "upstreams") && code == 200 && m.Complete != nil && *m.Complete {
			for name, v := range m.Values {
				if view == "upstreams" && name != "write" && name != "wait_header" && name != "sends" {
					continue
				}
				stages[name] = append(stages[name], v)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	switch view {
	case "requests":
		return details, nil
	case "edges":
		return nodes, nil
	case "failures":
		return failures, nil
	case "shapes":
		if restricted {
			for name, buckets := range shapes {
				for bucket, count := range buckets {
					if count < 5 {
						delete(buckets, bucket)
					}
				}
				if len(buckets) == 0 {
					delete(shapes, name)
				}
			}
		}
		return shapes, nil
	case "overview":
		return map[string]any{"large": totals, "hours": hours, "sizes": sizes, "unmatched_app": unmatched, "user_matched": tagged, "users": len(users), "slow_users": len(slowUsers)}, nil
	case "stages", "users", "upstreams":
		distribution := map[string]map[string]int64{}
		for name, v := range stages {
			n := len(v)
			if restricted && n < 5 {
				continue
			}
			slices.Sort(v)
			p50, p95 := v[(n-1)/2], v[(95*n-1)/100]
			if restricted {
				if name == "sends" || name == "body_stall_1s_count" || name == "body_stall_5s_count" || name == "body_stall_10s_count" {
					continue
				}
				distribution[name] = map[string]int64{"n": int64(n), "p50": p50 / 100 * 100, "p95": p95 / 100 * 100}
			} else {
				distribution[name] = map[string]int64{"n": int64(n), "p50": p50, "p95": p95, "max": v[n-1]}
			}
		}
		if view == "stages" {
			return distribution, nil
		}
		if view == "upstreams" {
			return map[string]any{"requests": totals.Requests, "stages": distribution}, nil
		}
		return map[string]any{"large": totals, "stages": distribution}, nil
	}
	return nil, errors.New("unknown diagnostic view")
}
