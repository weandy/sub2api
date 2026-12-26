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
	CDNPairs         []cdnComparison      `json:"cdn_pairs,omitempty"`
	Hosts            []string             `json:"hosts,omitempty"`
	Observations     []ingressObservation `json:"observations,omitempty"`
	ObservationStart int64                `json:"observations_since,omitempty"`
	Start            int64                `json:"start"`
	End              int64                `json:"end"`
	Since            int64                `json:"since"`
	Until            int64                `json:"until"`
	ParseErrors      int                  `json:"parse_errors,omitempty"`
	Partial          bool                 `json:"partial"`
	Outside          bool                 `json:"outside"`
	Data             any                  `json:"data"`
}

type uploadMetrics struct {
	Curve     map[string]int64  `json:"curve"`
	Transport uploadTransport   `json:"transport"`
	Complete  *bool             `json:"complete"`
	Ratio     *float64          `json:"body_completion_ratio"`
	Shape     map[string]string `json:"shape"`
	Values    map[string]int64  `json:"-"`
}

var diagnosticStages = []string{
	"body_read", "body_1mb", "body_5mb", "body_10mb", "body_15mb", "body_20mb",
	"auth", "body_decode", "body_parse", "security_audit", "scheduler", "user_wait", "account_wait",
	"connect", "write", "wait_header", "wait_byte", "header_read", "header_to_frame", "frame_to_visible", "output", "body_max_gap_ms", "tail_wait_ms",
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
	Requests        int                 `json:"requests"`
	Success         int                 `json:"success"`
	Matched         int                 `json:"matched"`
	Complete        int                 `json:"complete"`
	Incomplete      int                 `json:"incomplete"`
	Timed           int                 `json:"timed"`
	Slow30          int                 `json:"ge_30s"`
	Slow60          int                 `json:"ge_60s"`
	Slow120         int                 `json:"ge_120s"`
	Stalled         int                 `json:"gap_ge_5s"`
	Upload          *uploadDistribution `json:"upload,omitempty"`
	Profiles        []uploadProfile     `json:"profiles,omitempty"`
	NetworkProfiles []networkProfile    `json:"network_profiles,omitempty"`
}

// Only counts leave the aggregation. Unknown users contribute to the request
// totals, but never form a shared user in the concentration denominator.
type uploadCohort struct {
	Requests int `json:"requests"`
	Tagged   int `json:"tagged"`
	Users    int `json:"users"`
	Top1     int `json:"top1,omitempty"`
	Top3     int `json:"top3,omitempty"`
	counts   map[string]int
}

func (c *uploadCohort) add(user []byte) {
	c.Requests++
	if len(user) == 0 {
		return
	}
	if c.counts == nil {
		c.counts = make(map[string]int)
	}
	c.Tagged++
	c.counts[string(user)]++
}

func (c *uploadCohort) finish(restricted bool) {
	c.Users = len(c.counts)
	if restricted && c.Users < 5 {
		c.counts = nil
		return
	}
	var top [3]int
	for _, n := range c.counts {
		for i := range top {
			if n > top[i] {
				top[i], n = n, top[i]
			}
		}
	}
	c.Top1 = top[0]
	c.Top3 = top[0] + top[1] + top[2]
	c.counts = nil
}

type uploadDistribution struct {
	Samples      int             `json:"samples"`
	Bands        [5]int          `json:"bands"`
	MatchedUsers int             `json:"matched_users"`
	SpeedUsers   int             `json:"speed_users"`
	Slow         uploadCohort    `json:"below_1"`
	VerySlow     uploadCohort    `json:"below_0_5"`
	Long         uploadCohort    `json:"ge_60s"`
	users        map[string]bool // value records whether any speed measurement exists
}

func (d *uploadDistribution) observe(code int, m uploadMetrics, band sql.NullInt64, user []byte) {
	complete := code == 200 && m.Complete != nil && *m.Complete
	elapsed := m.Values["body_read"]
	measured := complete && elapsed > 0 && band.Valid && band.Int64 >= 0 && band.Int64 < int64(len(d.Bands))
	if len(user) > 0 {
		if d.users == nil {
			d.users = make(map[string]bool)
		}
		key := string(user)
		d.users[key] = d.users[key] || measured
	}
	if complete && elapsed >= 60000 {
		d.Long.add(user)
	}
	if !measured {
		return
	}
	d.Samples++
	d.Bands[band.Int64]++
	if band.Int64 < 2 {
		d.Slow.add(user)
	}
	if band.Int64 == 0 {
		d.VerySlow.add(user)
	}
}

func (d *uploadDistribution) finish(restricted bool) *uploadDistribution {
	d.MatchedUsers = len(d.users)
	for _, measured := range d.users {
		if measured {
			d.SpeedUsers++
		}
	}
	d.users = nil
	d.Slow.finish(restricted)
	d.VerySlow.finish(restricted)
	d.Long.finish(restricted)
	if restricted && d.Samples < 5 {
		return nil
	}
	return d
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

func (s *OpsService) RequestDiagnostics(ctx context.Context, view string, start, end time.Time, target int64, relative bool, filters ...AccessFilter) (*DiagnosticsResult, error) {
	if err := s.RequireMonitoringEnabled(ctx); err != nil {
		return nil, err
	}
	file := "responses-diagnostics.sqlite"
	limit := 7 * 24 * time.Hour
	if view == "sources" || view == "user-sources" {
		file = "responses-sources.sqlite"
		limit = 60 * 24 * time.Hour
	}
	if view == "access-log" {
		file = "responses-access.sqlite"
		limit = 30 * 24 * time.Hour
	}
	if !start.Before(end) || end.Sub(start) > limit {
		return nil, infraerrors.BadRequest("DIAGNOSTICS_RANGE", "Invalid diagnostics window")
	}
	if p := adminaccess.RestrictedFromContext(ctx); p != nil && !adminaccess.RouteAllowed(p.Policy, "GET", "/api/v1/admin/ops/diagnostics/"+view) {
		return nil, infraerrors.Forbidden("DIAGNOSTICS_FORBIDDEN", "Diagnostics permission required")
	}
	// Combining per-user exit reports with a raw address list can reveal an association
	// even without the user_id column (e.g. a single request in the selected window).
	if p := adminaccess.RestrictedFromContext(ctx); p != nil && (view == "user-sources" || view == "users") &&
		adminaccess.RouteAllowed(p.Policy, "GET", "/api/v1/admin/ops/diagnostics/access-log") && !canReadAccessUsers(ctx) {
		return nil, infraerrors.Forbidden("DIAGNOSTICS_FORBIDDEN", "Access log user association permission required")
	}
	if view == "access-log" && len(filters) != 0 && filters[0].UserID != 0 && !canReadAccessUsers(ctx) {
		return nil, infraerrors.Forbidden("DIAGNOSTICS_FORBIDDEN", "Access log user association permission required")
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
	result, err := readDiagnostics(ctx, filepath.Join(dir, file), view, start.Unix(), end.Unix(), target, relative, filters...)
	if errors.Is(err, errAccessCursor) {
		return nil, infraerrors.Conflict("DIAGNOSTICS_CURSOR_EXPIRED", "Refresh the access log to continue")
	}
	if err != nil {
		return nil, infraerrors.ServiceUnavailable("DIAGNOSTICS_UNAVAILABLE", "Responses diagnostics snapshot unavailable")
	}
	return result, nil
}

// The collector publishes by atomic rename. Use a single connection per view
// so the salt, counts and samples all come from the same immutable snapshot.
func readDiagnostics(ctx context.Context, path, view string, start, end, target int64, relative bool, filters ...AccessFilter) (*DiagnosticsResult, error) {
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
	if view == "access-log" {
		// A crash or a read between the two renames must not serve mismatched snapshots.
		u.Path = filepath.ToSlash(filepath.Join(filepath.Dir(u.Path), "responses-sources.sqlite"))
		if _, err = conn.ExecContext(ctx, "ATTACH DATABASE ? AS live", u.String()); err != nil {
			return nil, err
		}
		var matched bool
		err = conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM main.publication JOIN live.publication USING(generation))`).Scan(&matched)
		if err != nil || !matched {
			return nil, errors.New("access log publication incomplete")
		}
	}
	restricted := adminaccess.RestrictedFromContext(ctx) != nil && view != "requests" && view != "access-log"
	if relative {
		duration := end - start
		end = result.Until
		if restricted {
			end -= end % 300
		}
		start = end - duration
	}
	result.Start, result.End = start, min(end, result.Until)
	if result.Start < result.Since {
		result.Start = result.Since
	}
	if restricted {
		// Clip to actual coverage before discarding partial five-minute buckets.
		result.Start = (result.Start + 299) / 300 * 300
		result.End = result.End / 300 * 300
	}
	result.Outside = result.End <= result.Start
	result.Partial = start != result.Start || end != result.End
	if result.Outside {
		result.Start, result.End = 0, 0
	}
	start, end = result.Start, result.End
	if view == "sources" || view == "user-sources" || view == "access-log" {
		var filter AccessFilter
		if len(filters) > 0 {
			filter = filters[0]
		}
		if view == "access-log" && filter.Before != "" && result.Partial {
			return nil, errAccessCursor
		}
		var userKey []byte
		if view == "user-sources" {
			userKey, err = sourceUserKey(salt, target)
			if err != nil {
				return nil, err
			}
		}
		result.Hosts, err = endpointHosts(ctx, conn, start, end, view == "access-log", userKey)
		if err != nil {
			return nil, err
		}
		if view == "access-log" {
			result.Data, err = readAccessLog(ctx, conn, start, end, filter)
		} else {
			result.Data, err = readAccessSources(ctx, conn, start, end, userKey, restricted, filter.Host)
		}
		return &result, err
	}
	business, err := businessViews(ctx, conn)
	if err != nil {
		return nil, err
	}
	if view != "overview" {
		result.ParseErrors = 0
	}
	if view == "body-sizes" || view == "overview" {
		sizes := map[string]int{}
		rows, err := conn.QueryContext(ctx, "SELECT size,sum(requests) FROM traffic WHERE at>=? AND at<? AND requests>0 GROUP BY size", start, end)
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
	// A rolling upgrade may serve an older snapshot until the next publication.
	band := "NULL"
	if view == "overview" || view == "edges" {
		var available bool
		if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('large') WHERE name='speed_band')").Scan(&available); err != nil {
			return nil, err
		}
		if available {
			band = "speed_band"
		}
	}
	link := "NULL"
	if view == "requests" && adminaccess.RestrictedFromContext(ctx) == nil {
		var available bool
		if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='upload_links')").Scan(&available); err != nil {
			return nil, err
		}
		if available {
			link = "(SELECT detail FROM upload_links l WHERE l.event_tag=large.event_tag AND l.at=large.at)"
		}
	}
	query := "SELECT at,edge,status,user_tag,data," + band + "," + link + " FROM large WHERE at>=? AND at<?"
	args := []any{start, end}
	var targetTag []byte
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
		targetTag = mac.Sum(nil)
		args = append(args, targetTag)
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
	if err == nil && business && view == "overview" && !restricted {
		var all, large int
		err = conn.QueryRowContext(ctx, "SELECT count(*),coalesce(sum(large),0) FROM probes WHERE at>=? AND at<?", start, end).Scan(&all, &large)
		result.Data.(map[string]any)["excluded_probes"] = map[string]int{"all": all, "large": large}
		if err == nil && !result.Outside {
			err = addStallPatterns(ctx, conn, &result)
		}
	}
	if err == nil && !result.Outside && (view == "users" || view == "edges" || view == "overview") {
		err = addUploadProfiles(ctx, conn, &result, view, targetTag)
		if err == nil {
			err = addNetworkDiagnostics(ctx, conn, &result, view, targetTag)
		}
		if err == nil && view == "overview" {
			err = addLifecycle(ctx, conn, &result, restricted)
		}
	}
	if err == nil && view == "edges" && !restricted && !result.Outside {
		err = addObservations(ctx, conn, &result)
		if err == nil && business {
			result.CDNPairs, err = compareCDNs(ctx, conn, start, end)
		}
	}
	if err == nil && !result.Outside && (view == "upstreams" || (view == "overview" && !restricted)) {
		err = addWorkloads(ctx, conn, &result, targetTag, restricted)
		if err == nil && business && !restricted {
			err = addWaitFactors(ctx, conn, &result, targetTag)
		}
	}
	return &result, err
}

func projectDiagnostics(rows *sql.Rows, view string, sizes any, restricted bool) (any, error) {
	var totals uploadTotals
	var unmatched, tagged int
	var distribution uploadDistribution
	curves := map[uploadTransport]*curveGroup{}
	nodes := map[string]*uploadTotals{}
	hours := map[int64]*uploadTotals{}
	stages := map[string][]int64{}
	failures := map[string]int{}
	shapes := map[string]map[string]int{}
	details := make([]map[string]any, 0)
	for rows.Next() {
		var at int64
		var status, band sql.NullInt64
		var node sql.NullString
		var user, raw, link []byte
		if err := rows.Scan(&at, &node, &status, &user, &raw, &band, &link); err != nil {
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
			detail := map[string]any{"at": at, "status": code, "complete": m.Complete, "ratio": m.Ratio, "metrics": m.Values}
			if len(link) > 0 {
				var observation uploadObservation
				if err := json.Unmarshal(link, &observation); err != nil {
					return nil, err
				}
				detail["upload_link"] = observation
			}
			if m.Curve != nil {
				if m.Complete != nil {
					m.Transport.Complete = *m.Complete
				}
				detail["curve"] = m.Curve
				detail["transport"] = m.Transport
			}
			details = append(details, detail)
		case "edges":
			name := node.String
			if name == "" {
				name = "unmarked"
			}
			if nodes[name] == nil {
				nodes[name] = &uploadTotals{Upload: &uploadDistribution{}}
			}
			nodes[name].count(code, m)
			nodes[name].Upload.observe(code, m, band, user)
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
			if m.Curve != nil && m.Complete != nil {
				key := m.Transport
				key.Complete = *m.Complete
				if curves[key] == nil {
					curves[key] = &curveGroup{Transport: key, values: map[string][]int64{}}
				}
				curves[key].observe(m)
			}
			hour := at - at%3600
			if hours[hour] == nil {
				hours[hour] = &uploadTotals{}
			}
			hours[hour].count(code, m)
			distribution.observe(code, m, band, user)
			if len(user) > 0 {
				tagged++
			}
		}
		if (view == "stages" || view == "users" || view == "upstreams") && code == 200 && m.Complete != nil && *m.Complete {
			for name, v := range m.Values {
				if view == "upstreams" {
					switch name {
					case "connect", "write", "wait_header", "wait_byte", "header_read", "header_to_frame", "frame_to_visible", "sends":
					default:
						continue
					}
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
		for _, node := range nodes {
			node.Upload = node.Upload.finish(restricted)
		}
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
		totals.Upload = distribution.finish(restricted)
		summary := map[string]any{"large": totals, "hours": hours, "sizes": sizes, "unmatched_app": unmatched,
			"user_matched": tagged, "users": distribution.MatchedUsers, "slow_users": distribution.Long.Users}
		if groups := curveSummary(curves, restricted); len(groups) > 0 {
			summary["upload_curves"] = groups
		}
		return summary, nil
	case "stages", "users", "upstreams":
		distribution := stageDistribution(stages, restricted)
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

func stageDistribution(stages map[string][]int64, restricted bool) map[string]map[string]int64 {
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
			step := int64(100)
			if name == "output_tokens_per_s" {
				step = 10
			}
			distribution[name] = map[string]int64{"n": int64(n), "p50": p50 / step * step, "p95": p95 / step * step}
		} else {
			distribution[name] = map[string]int64{"n": int64(n), "p50": p50, "p95": p95, "max": v[n-1]}
		}
	}
	return distribution
}
