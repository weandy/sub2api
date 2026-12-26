package service

import (
	"context"
	"database/sql"
	"math"
)

// Temporary views are local to one read-only snapshot connection. Keep the
// collector's raw rows intact for overlap checks and access-log reconciliation.
func businessViews(ctx context.Context, conn *sql.Conn) (bool, error) {
	var available bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='probes')").Scan(&available); err != nil || !available {
		return false, err
	}
	for _, table := range []string{"network", "uploads", "workloads"} {
		_, err := conn.ExecContext(ctx, "CREATE TEMP VIEW "+table+" AS SELECT e.* FROM main."+table+` e
            WHERE NOT EXISTS (SELECT 1 FROM main.probes p WHERE p.event_tag=e.event_tag AND p.at=e.at)`)
		if err != nil {
			return false, err
		}
	}
	_, err := conn.ExecContext(ctx, `
        CREATE TEMP VIEW traffic AS
          SELECT t.at,t.size,t.requests-(SELECT count(*) FROM main.probes p WHERE p.at=t.at AND p.size=t.size) AS requests
          FROM main.traffic t;
        CREATE TEMP VIEW large AS
          SELECT e.rowid AS rowid,e.at,e.edge,e.status,e.user_tag,e.account_tag,e.event_tag,e.speed_band,
            CASE WHEN t.phases IS NULL THEN e.data ELSE json_patch(e.data,t.phases) END AS data
          FROM main.large e LEFT JOIN main.transfers t ON t.event_tag=e.event_tag AND t.at=e.at
          WHERE NOT EXISTS (SELECT 1 FROM main.probes p WHERE p.event_tag=e.event_tag AND p.at=e.at);
        CREATE TEMP VIEW lifecycle AS
          SELECT e.at,e.event_tag,e.status,e.app_status,
            CASE WHEN t.phases IS NULL THEN e.data ELSE json_patch(e.data,t.phases) END AS data
          FROM main.lifecycle e LEFT JOIN main.transfers t ON t.event_tag=e.event_tag AND t.at=e.at
          WHERE NOT EXISTS (SELECT 1 FROM main.probes p WHERE p.event_tag=e.event_tag AND p.at=e.at);`)
	return err == nil, err
}

type cdnComparison struct {
	Large             bool     `json:"large"`
	Cloudflare        int      `json:"cloudflare"`
	Dooki             int      `json:"dooki"`
	Users             int      `json:"users"`
	Pairs             int      `json:"pairs"`
	VisiblePairs      int      `json:"visible_pairs"`
	CloudflareMS      *float64 `json:"cloudflare_ms"`
	DookiMS           *float64 `json:"dooki_ms"`
	CloudflareVisible *float64 `json:"cloudflare_visible"`
	DookiVisible      *float64 `json:"dooki_visible"`
	DeltaPct          *float64 `json:"delta_pct"`
}

type cdnSample struct {
	at      int64
	cdn     string
	ms      float64
	visible sql.NullFloat64
}

type cdnPairs struct {
	cdnComparison
	users                                             map[string]bool
	cfRead, dookiRead, cfVisible, dookiVisible, delta []float64
}

func (p *cdnPairs) pair(user string, cf, dooki cdnSample) {
	if cf.cdn == "dooki" {
		cf, dooki = dooki, cf
	}
	p.users[user] = true
	p.cfRead = append(p.cfRead, cf.ms)
	p.dookiRead = append(p.dookiRead, dooki.ms)
	p.delta = append(p.delta, 100*(dooki.ms/cf.ms-1))
	if cf.visible.Valid && dooki.visible.Valid {
		p.cfVisible = append(p.cfVisible, cf.visible.Float64)
		p.dookiVisible = append(p.dookiVisible, dooki.visible.Float64)
	}
}

func (p *cdnPairs) finish() cdnComparison {
	p.Users = len(p.users)
	p.Pairs = len(p.delta)
	p.VisiblePairs = len(p.cfVisible)
	if p.Pairs > 0 {
		cf, dooki, delta := medianUpload(p.cfRead), medianUpload(p.dookiRead), medianUpload(p.delta)
		p.CloudflareMS, p.DookiMS, p.DeltaPct = &cf, &dooki, &delta
	}
	if p.VisiblePairs > 0 {
		cf, dooki := medianUpload(p.cfVisible), medianUpload(p.dookiVisible)
		p.CloudflareVisible, p.DookiVisible = &cf, &dooki
	}
	return p.cdnComparison
}

// Match chronologically in disjoint 1.1x wire-size bands anchored at 10 MB.
// Each sample is consumed at most once. Only aggregate results leave this scope.
func compareCDNs(ctx context.Context, conn *sql.Conn, start, end int64) ([]cdnComparison, error) {
	rows, err := conn.QueryContext(ctx, `
        SELECT u.user_tag,u.at,o.cdn,t.body_bytes,u.read_ms,json_extract(l.data,'$.first_visible_output')
        FROM uploads u JOIN observations o USING(event_tag,at)
        JOIN transfers t USING(event_tag,at) JOIN main.lifecycle l USING(event_tag,at)
        WHERE u.at>=? AND u.at<? AND o.cdn IN ('cloudflare','dooki')
          AND u.user_tag IS NOT NULL AND u.read_ms>0 AND t.body_bytes>0
          AND l.status=200 AND l.app_status=200
          AND json_extract(l.data,'$.terminal_state') IN ('completed','done','non_stream')
          AND json_extract(l.data,'$.disconnect_stage') IS NULL
        ORDER BY u.user_tag,u.at,u.event_tag`, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	large, small := cdnPairs{users: map[string]bool{}}, cdnPairs{users: map[string]bool{}}
	large.Large = true
	var lastUser string
	pending := map[int][]cdnSample{}
	for rows.Next() {
		var user string
		var bytes int64
		var s cdnSample
		if err = rows.Scan(&user, &s.at, &s.cdn, &bytes, &s.ms, &s.visible); err != nil {
			return nil, err
		}
		if user == "" {
			continue
		}
		if user != lastUser {
			clear(pending)
			lastUser = user
		}
		group := &small
		if bytes > 10_000_000 {
			group = &large
		}
		if s.cdn == "cloudflare" {
			group.Cloudflare++
		} else {
			group.Dooki++
		}
		band := int(math.Ceil(math.Log(float64(bytes)/10_000_000) / math.Log(1.1)))
		queue := pending[band]
		for len(queue) > 0 && s.at-queue[0].at > 86400 {
			queue = queue[1:]
		}
		if len(queue) > 0 && queue[0].cdn != s.cdn {
			group.pair(user, queue[0], s)
			pending[band] = queue[1:]
		} else {
			pending[band] = append(queue, s)
		}
	}
	return []cdnComparison{large.finish(), small.finish()}, rows.Err()
}
