package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

type stallPatterns struct {
	Requests  int `json:"requests"`
	Missing   int `json:"missing"`
	Truncated int `json:"truncated"`
	None      int `json:"none"`
	Short     int `json:"insufficient"`
	Irregular int `json:"irregular"`
	Repeated  int `json:"repeated"`
	Periodic  int `json:"periodic"`
	Both      int `json:"both"`
}

// Duration concentration and start-to-start periodicity are independent.
// Require at least three matching observations and 75% support for each.
func (p *stallPatterns) observe(o uploadObservation) {
	if o.Omitted > 0 {
		p.Truncated++
		return
	}
	if len(o.Stalls) == 0 {
		p.None++
		return
	}
	if len(o.Stalls) < 3 {
		p.Short++
		return
	}
	short, long := 0, 0
	var periods []int64
	for i, stall := range o.Stalls {
		switch ms := stall.DurationMS; {
		case ms >= 2160 && ms <= 2640:
			short++
		case ms >= 4320 && ms <= 5280:
			long++
		}
		if i > 0 {
			periods = append(periods, stall.OffsetMS-o.Stalls[i-1].OffsetMS)
		}
	}
	repeated := (short+long)*4 >= 3*len(o.Stalls) && short+long >= 3
	slices.Sort(periods)
	median := periods[(len(periods)-1)/2]
	regular := 0
	for _, v := range periods {
		if v*10 >= 9*median && v*10 <= 11*median {
			regular++
		}
	}
	periodic := regular >= 3 && regular*4 >= 3*len(periods)
	switch {
	case periodic && repeated:
		p.Both++
	case periodic:
		p.Periodic++
	case repeated:
		p.Repeated++
	case len(periods) < 3:
		p.Short++
	default:
		p.Irregular++
	}
}

func addStallPatterns(ctx context.Context, conn *sql.Conn, result *DiagnosticsResult) error {
	var available bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='upload_links')").Scan(&available); err != nil || !available {
		return err
	}
	rows, err := conn.QueryContext(ctx, `SELECT l.detail FROM large b JOIN network n USING(at,event_tag)
		LEFT JOIN upload_links l USING(at,event_tag) WHERE b.at>=? AND b.at<? AND b.status IS NOT NULL
		AND n.protocol='HTTP/1.1'`, result.Start, result.End)
	if err != nil {
		return err
	}
	defer rows.Close()
	var stats stallPatterns
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		stats.Requests++
		if len(raw) == 0 {
			stats.Missing++
			continue
		}
		var o uploadObservation
		if err := json.Unmarshal(raw, &o); err != nil {
			return err
		}
		stats.observe(o)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	result.Data.(map[string]any)["http11_stalls"] = stats
	return nil
}
