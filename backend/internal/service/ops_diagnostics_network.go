package service

import (
	"context"
	"database/sql"
	"slices"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
)

type networkProfile struct {
	uploadProfile
	Path            string   `json:"path"`
	P95ReadMS       *float64 `json:"p95_read_ms,omitempty"`
	BelowOneSamples *int     `json:"samples_below_1,omitempty"`
	PreviousSamples int      `json:"previous_samples,omitempty"`
	PreviousSpeed   *float64 `json:"previous_p50_mbps,omitempty"`
}

type networkDistribution struct {
	Path      string         `json:"path"`
	Edge      string         `json:"edge"`
	Size      string         `json:"size"`
	Requests  int            `json:"requests"`
	Non200    int            `json:"non_200"`
	RTT       map[string]int `json:"peer_rtt"`
	Variation map[string]int `json:"peer_rttvar"`
	Reuse     map[string]int `json:"connection_use"`
	Protocol  map[string]int `json:"protocol"`
}

type listenerCounters struct {
	Peer            string `json:"peer"`
	Minutes         int64  `json:"minutes"`
	Intervals       int64  `json:"intervals"`
	SocketIntervals int64  `json:"socket_intervals"`
	DataOut         int64  `json:"data_out"`
	RetransOut      int64  `json:"retrans_out"`
	DataIn          int64  `json:"data_in"`
	OutOfOrderIn    int64  `json:"ooo_in"`
}

func addNetworkDiagnostics(ctx context.Context, conn *sql.Conn, result *DiagnosticsResult, view string, target []byte) error {
	principal := adminaccess.RestrictedFromContext(ctx)
	if principal != nil && (view == "overview" || !adminaccess.RouteAllowed(principal.Policy, "GET", "/api/v1/admin/ops/diagnostics/edges")) {
		return nil
	}
	var available bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='network')").Scan(&available); err != nil || !available {
		return err
	}
	if view == "overview" {
		return addNetworkOverview(ctx, conn, result)
	}
	if view == "users" && principal == nil {
		if err := addExitProfiles(ctx, conn, result, target); err != nil {
			return err
		}
	}
	return addNetworkProfiles(ctx, conn, result, target, principal != nil)
}

func addNetworkOverview(ctx context.Context, conn *sql.Conn, result *DiagnosticsResult) error {
	data := result.Data.(map[string]any)
	rows, err := conn.QueryContext(ctx, `SELECT path,coalesce(nullif(edge,''),'unmarked'),size,status,protocol,rtt,rttvar,reuse
		FROM network WHERE at>=? AND at<? ORDER BY path,edge,size`, result.Start, result.End)
	if err != nil {
		return err
	}
	defer rows.Close()
	var groups []*networkDistribution
	var g *networkDistribution
	for rows.Next() {
		var path, edge, size, protocol, rtt, variation, reuse string
		var status int
		if err = rows.Scan(&path, &edge, &size, &status, &protocol, &rtt, &variation, &reuse); err != nil {
			return err
		}
		if g == nil || g.Path != path || g.Edge != edge || g.Size != size {
			g = &networkDistribution{Path: path, Edge: edge, Size: size, RTT: map[string]int{}, Variation: map[string]int{},
				Reuse: map[string]int{}, Protocol: map[string]int{}}
			groups = append(groups, g)
		}
		g.Requests++
		if status != 200 {
			g.Non200++
		}
		g.RTT[rtt]++
		g.Variation[variation]++
		g.Reuse[reuse]++
		g.Protocol[protocol]++
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(groups) > 0 {
		data["network"] = groups
	}
	// Listener-wide counters use complete minutes only. They cannot be
	// assigned to a request or user, even on a quiet connection.
	samples, err := conn.QueryContext(ctx, `SELECT peer,count(*),sum(intervals),sum(socket_intervals),
		sum(data_out),sum(retrans_out),sum(data_in),sum(ooo_in)
		FROM listener_tcp WHERE at>=? AND at+60<=? GROUP BY peer`, result.Start, result.End)
	if err != nil {
		return err
	}
	defer samples.Close()
	var listener []listenerCounters
	for samples.Next() {
		var c listenerCounters
		if err = samples.Scan(&c.Peer, &c.Minutes, &c.Intervals, &c.SocketIntervals, &c.DataOut, &c.RetransOut, &c.DataIn, &c.OutOfOrderIn); err != nil {
			return err
		}
		listener = append(listener, c)
	}
	if len(listener) > 0 {
		data["listener_tcp"] = listener
	}
	return samples.Err()
}

func addNetworkProfiles(ctx context.Context, conn *sql.Conn, result *DiagnosticsResult, target []byte, restricted bool) error {
	targeted := len(target) > 0
	start := result.Start
	query := `SELECT n.path,coalesce(nullif(n.edge,''),'unmarked'),n.size,u.user_tag,u.at,u.read_ms,u.kbps
		FROM uploads u JOIN network n ON n.event_tag=u.event_tag AND n.at=u.at
		WHERE u.at>=? AND u.at<?`
	if targeted && !restricted {
		var first sql.NullInt64
		if err := conn.QueryRowContext(ctx, "SELECT min(at) FROM network WHERE at<?", result.End).Scan(&first); err != nil || !first.Valid {
			return err
		}
		result.Data.(map[string]any)["network_since"] = first.Int64
		start = result.Start - (result.End - result.Start)
		if start < first.Int64 {
			start = first.Int64
		}
	}
	args := []any{start, result.End}
	if targeted && restricted {
		query += " AND u.user_tag=?"
		args = append(args, target)
	} else if targeted {
		query += ` AND (u.at>=? OR u.user_tag=?) AND (n.path,n.edge,n.size) IN (
			SELECT h.path,h.edge,h.size FROM uploads t JOIN network h ON h.event_tag=t.event_tag AND h.at=t.at
			WHERE t.user_tag=? AND t.at>=? AND t.at<?)`
		args = append(args, result.Start, target, target, result.Start, result.End)
	}
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	type key struct{ path, edge, size string }
	groups := map[key]*profileGroup{}
	previous := map[key][]float64{}
	var keys []key
	for rows.Next() {
		var k key
		var user []byte
		var at int64
		var ms, speed sql.NullInt64
		if err = rows.Scan(&k.path, &k.edge, &k.size, &user, &at, &ms, &speed); err != nil {
			return err
		}
		if at < result.Start {
			if ms.Valid && ms.Int64 > 0 && speed.Valid && speed.Int64 >= 0 {
				previous[k] = append(previous[k], float64(speed.Int64)/1000)
			}
			continue
		}
		g := groups[k]
		if g == nil {
			g = &profileGroup{path: k.path, uploadProfile: uploadProfile{Edge: k.edge, Size: k.size}, byUser: map[string][]float64{}}
			groups[k] = g
			keys = append(keys, k)
		}
		g.observe(string(user), ms, speed, targeted, !targeted || string(user) == string(target))
	}
	if err = rows.Err(); err != nil {
		return err
	}
	var profiles []networkProfile
	for _, k := range keys {
		g := groups[k]
		if !g.finish(restricted, targeted) {
			continue
		}
		p := networkProfile{uploadProfile: g.uploadProfile, Path: k.path}
		if g.Samples > 0 {
			// finish sorts both slices when computing medians.
			p95 := g.durations[(95*g.Samples-1)/100]
			if restricted {
				p95 = float64(int64(p95) / 100 * 100)
			} else {
				below, _ := slices.BinarySearch(g.speeds, 1.0)
				p.BelowOneSamples = &below
			}
			p.P95ReadMS = &p95
		}
		if values := previous[k]; len(values) > 0 && g.comparable() {
			speed := medianUpload(values)
			p.PreviousSpeed, p.PreviousSamples = &speed, len(values)
		}
		if targeted {
			profiles = append(profiles, p)
			continue
		}
		nodes := result.Data.(map[string]*uploadTotals)
		if nodes[k.edge] == nil {
			nodes[k.edge] = &uploadTotals{}
		}
		node := nodes[k.edge]
		node.NetworkProfiles = append(node.NetworkProfiles, p)
	}
	if len(profiles) > 0 {
		data := result.Data.(map[string]any)
		data["network_profiles"] = profiles
		if start < result.Start {
			data["previous_start"] = start
		}
	}
	return nil
}
