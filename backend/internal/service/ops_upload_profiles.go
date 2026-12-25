package service

import (
	"context"
	"database/sql"
	"slices"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
)

// Successful uniquely linked requests are the denominator, including legacy
// unsampled reads and reads below the clock resolution.
type uploadProfile struct {
	Edge    string   `json:"edge"`
	Size    string   `json:"size"`
	Success int      `json:"success"`
	ZeroMS  int      `json:"zero_ms"`
	Samples int      `json:"samples"`
	Speed   *float64 `json:"p50_mbps,omitempty"`
	ReadMS  *float64 `json:"p50_read_ms,omitempty"`
	// For a lookup these are OTHER users. For an edge these are all users.
	ComparedUsers int      `json:"compared_users"`
	UserMedian    *float64 `json:"user_median_mbps,omitempty"`
	BelowOne      int      `json:"users_below_1"`
}

type profileGroup struct {
	uploadProfile
	speeds, durations []float64
	byUser            map[string][]float64
	path              string
}

func (g *profileGroup) comparable() bool {
	return g.Size != "unknown" && g.Size != "0" && (g.Edge != "unmarked" || g.path == "direct" || g.path == "proxy")
}

func (g *profileGroup) observe(user string, ms, speed sql.NullInt64, targeted, inScope bool) {
	if inScope {
		g.Success++
		if ms.Valid && ms.Int64 == 0 {
			g.ZeroMS++
		}
	}
	if !ms.Valid || ms.Int64 <= 0 || !speed.Valid || speed.Int64 < 0 {
		return
	}
	rate := float64(speed.Int64) / 1000
	if inScope {
		g.speeds = append(g.speeds, rate)
		g.durations = append(g.durations, float64(ms.Int64))
	}
	if !targeted || (!inScope && g.comparable()) {
		g.byUser[user] = append(g.byUser[user], rate)
	}
}

func medianUpload(values []float64) float64 {
	slices.Sort(values)
	n := len(values)
	return (values[(n-1)/2] + values[n/2]) / 2
}

func (g *profileGroup) finish(restricted, targeted bool) bool {
	g.Samples = len(g.speeds)
	g.ComparedUsers = len(g.byUser)
	if g.Success == 0 || restricted && (g.Samples < 5 || !targeted && g.ComparedUsers < 5) {
		return false
	}
	if g.Samples > 0 {
		speed, ms := medianUpload(g.speeds), medianUpload(g.durations)
		if restricted {
			speed = float64(int64(speed*10)) / 10
			ms = float64(int64(ms/100) * 100)
		}
		g.Speed, g.ReadMS = &speed, &ms
	}
	if !g.comparable() {
		return true
	}
	medians := make([]float64, 0, len(g.byUser))
	for _, speeds := range g.byUser {
		m := medianUpload(speeds)
		if m < 1 {
			g.BelowOne++
		}
		medians = append(medians, m)
	}
	if len(medians) > 0 {
		m := medianUpload(medians)
		if restricted {
			m = float64(int64(m*10)) / 10
		}
		g.UserMedian = &m
	}
	return true
}

func addUploadProfiles(ctx context.Context, conn *sql.Conn, result *DiagnosticsResult, view string, target []byte) error {
	var available bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='uploads')").Scan(&available); err != nil || !available {
		return err
	}
	principal := adminaccess.RestrictedFromContext(ctx)
	restricted := principal != nil
	since := result.Since
	var compactSince sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='upload_window')").Scan(&available); err != nil {
		return err
	}
	if available {
		if err := conn.QueryRowContext(ctx, "SELECT since,compact_since FROM upload_window").Scan(&since, &compactSince); err != nil && err != sql.ErrNoRows {
			return err
		}
	}
	if view == "overview" {
		if restricted {
			return nil
		}
		var linked, measured, users, timedUsers int
		err := conn.QueryRowContext(ctx, `SELECT count(*),count(kbps),count(DISTINCT user_tag),
			count(DISTINCT CASE WHEN kbps IS NOT NULL THEN user_tag END)
			FROM uploads WHERE at>=? AND at<?`, result.Start, result.End).Scan(&linked, &measured, &users, &timedUsers)
		if err != nil {
			return err
		}
		result.Data.(map[string]any)["upload_coverage"] = map[string]int{
			"linked": linked, "measured": measured, "users": users, "measured_users": timedUsers,
			"since": int(since), "compact_since": int(compactSince.Int64),
		}
		return nil
	}
	targeted := view == "users"
	// An individual lookup key grants no access to other users. Without
	// the node permission it receives only a breakdown by declared size.
	query := "SELECT edge,size,user_tag,read_ms,kbps FROM uploads WHERE at>=? AND at<?"
	start := result.Start
	if start < since {
		start = since
	}
	if restricted {
		start = (start + 299) / 300 * 300
	}
	args := []any{start, result.End}
	hideNode := false
	if targeted && !restricted {
		query += " AND (edge,size) IN (SELECT DISTINCT edge,size FROM uploads WHERE user_tag=? AND at>=? AND at<?)"
		args = append(args, target, start, result.End)
	} else if targeted {
		query += " AND user_tag=?"
		args = append(args, target)
		hideNode = !adminaccess.RouteAllowed(principal.Policy, "GET", "/api/v1/admin/ops/diagnostics/edges")
	}
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	type bucket struct{ edge, size string }
	groups := make(map[bucket]*profileGroup)
	for rows.Next() {
		var key bucket
		var user []byte
		var ms, speed sql.NullInt64
		if err := rows.Scan(&key.edge, &key.size, &user, &ms, &speed); err != nil {
			return err
		}
		if hideNode {
			key.edge = ""
		} else if key.edge == "" {
			key.edge = "unmarked"
		}
		g := groups[key]
		if g == nil {
			g = &profileGroup{uploadProfile: uploadProfile{Edge: key.edge, Size: key.size}, byUser: make(map[string][]float64)}
			groups[key] = g
		}
		g.observe(string(user), ms, speed, targeted, !targeted || string(user) == string(target))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	profiles := make([]uploadProfile, 0)
	for _, g := range groups {
		if !g.finish(restricted, targeted) {
			continue
		}
		if targeted {
			profiles = append(profiles, g.uploadProfile)
			continue
		}
		nodes := result.Data.(map[string]*uploadTotals)
		if nodes[g.Edge] == nil {
			nodes[g.Edge] = &uploadTotals{}
		}
		node := nodes[g.Edge]
		node.Profiles = append(node.Profiles, g.uploadProfile)
	}
	if targeted {
		result.Data.(map[string]any)["profiles"] = profiles
	}
	return nil
}
