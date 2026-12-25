package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requestdiag"
)

type tcpObservation struct {
	Samples      int    `json:"samples"`
	CoveredMS    int64  `json:"covered_ms"`
	QueueMax     int64  `json:"queue_max"`
	AllocatedMax int64  `json:"allocated_max"`
	CapacityMax  int64  `json:"capacity_max"`
	RTTMin       int64  `json:"rtt_min_us"`
	RTTMax       int64  `json:"rtt_max_us"`
	VariationMax int64  `json:"variation_max_us"`
	Received     *int64 `json:"received,omitempty"`
	RetransOut   *int64 `json:"retrans_out,omitempty"`
	OOOIn        *int64 `json:"ooo_in,omitempty"`
}

type stallObservation struct {
	requestdiag.UploadStall
	PeriodMS *int64          `json:"period_ms,omitempty"`
	TCP      *tcpObservation `json:"tcp,omitempty"`
}

type uploadObservation struct {
	Path            string             `json:"path"`
	Reuse           string             `json:"reuse"`
	SharedPossible  bool               `json:"shared_possible"`
	Coverage        string             `json:"coverage"`
	TCP             *tcpObservation    `json:"tcp,omitempty"`
	Stalls          []stallObservation `json:"stalls"`
	Omitted         int                `json:"omitted"`
	DurationsNear5s int                `json:"durations_near_5s"`
	PeriodsNear5s   int                `json:"periods_near_5s"`
}

type exitDimensions struct {
	Exit     string `json:"exit"`
	Path     string `json:"path"`
	Edge     string `json:"edge"`
	Size     string `json:"size"`
	Protocol string `json:"protocol"`
	Reuse    string `json:"reuse"`
}

type exitProfile struct {
	exitDimensions
	Success           int      `json:"success"`
	Samples           int      `json:"samples"`
	Speed             *float64 `json:"p50_MBps,omitempty"`
	ReadMS            *float64 `json:"p50_read_ms,omitempty"`
	Timelines         int      `json:"timelines"`
	Stalled           int      `json:"stalled"`
	TCPSampled        int      `json:"tcp_sampled"`
	StallsSampled     int      `json:"stalls_sampled"`
	StallMS           int64    `json:"listed_stall_ms"`
	CoveredStallMS    int64    `json:"covered_stall_ms"`
	Connections       int      `json:"connections"`
	speeds, durations []float64
}

type connectionRead struct {
	exitDimensions
	Connection int    `json:"connection"`
	ReadMS     *int64 `json:"read_ms,omitempty"`
	KBps       *int64 `json:"kBps,omitempty"`
	Stalls     int    `json:"stalls"`
	Coverage   string `json:"coverage"`
}

func alias(ids map[string]int, tag string) int {
	if ids[tag] == 0 {
		ids[tag] = len(ids) + 1
	}
	return ids[tag]
}

// Full admin only. Aliases have meaning only inside one targeted response.
// Use the same uniquely linked ingress-200 population as upload profiles.
func addExitProfiles(ctx context.Context, conn *sql.Conn, result *DiagnosticsResult, target []byte) error {
	var available bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='upload_links')").Scan(&available); err != nil || !available {
		return err
	}
	const maxReads = 20000
	rows, err := conn.QueryContext(ctx, `SELECT l.exit_tag,l.connection_tag,n.path,coalesce(nullif(n.edge,''),'unmarked'),
        n.size,n.protocol,n.reuse,u.read_ms,u.kbps,l.detail FROM uploads u
        JOIN upload_links l ON l.event_tag=u.event_tag AND l.at=u.at
        JOIN network n ON n.event_tag=u.event_tag AND n.at=u.at
        WHERE u.user_tag=? AND u.at>=? AND u.at<? AND l.connection_tag IS NOT NULL
        ORDER BY u.at DESC,u.rowid DESC LIMIT ?`, target, result.Start, result.End, maxReads+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	exits, connections := map[string]int{}, map[string]int{}
	groups := map[exitDimensions]*exitProfile{}
	type membership struct {
		dimensions exitDimensions
		connection int
	}
	seen := map[membership]bool{}
	var profiles []*exitProfile
	var recent []connectionRead
	data := result.Data.(map[string]any)
	total := 0
	for rows.Next() {
		if total == maxReads {
			data["exit_profiles_truncated"] = true
			break
		}
		total++
		var d exitDimensions
		var exit, connection, detail []byte
		var ms, speed *int64
		if err := rows.Scan(&exit, &connection, &d.Path, &d.Edge, &d.Size, &d.Protocol, &d.Reuse, &ms, &speed, &detail); err != nil {
			return err
		}
		d.Exit = "unknown"
		if len(exit) > 0 {
			d.Exit = "exit-" + strconv.Itoa(alias(exits, string(exit)))
		}
		id := alias(connections, string(connection))
		g := groups[d]
		if g == nil {
			g = &exitProfile{exitDimensions: d}
			groups[d] = g
			profiles = append(profiles, g)
		}
		g.Success++
		key := membership{d, id}
		if !seen[key] {
			seen[key] = true
			g.Connections++
		}
		if ms != nil && *ms > 0 && speed != nil && *speed >= 0 {
			g.speeds = append(g.speeds, float64(*speed)/1000)
			g.durations = append(g.durations, float64(*ms))
		}
		if len(detail) == 0 {
			continue
		}
		var o uploadObservation
		if err := json.Unmarshal(detail, &o); err != nil {
			return err
		}
		g.Timelines++
		stalls := len(o.Stalls) + o.Omitted
		if stalls > 0 {
			g.Stalled++
		}
		if o.Coverage == "sampled" {
			g.TCPSampled++
		}
		for _, s := range o.Stalls {
			g.StallMS += s.DurationMS
			if s.TCP != nil && s.TCP.CoveredMS > 0 {
				g.StallsSampled++
				g.CoveredStallMS += s.TCP.CoveredMS
			}
		}
		if len(recent) < 100 {
			recent = append(recent, connectionRead{d, id, ms, speed, stalls, o.Coverage})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, g := range profiles {
		g.Samples = len(g.speeds)
		if g.Samples > 0 {
			speed, ms := medianUpload(g.speeds), medianUpload(g.durations)
			g.Speed, g.ReadMS = &speed, &ms
		}
	}
	if len(profiles) > 0 {
		data["exit_profiles"] = profiles
	}
	if len(recent) > 0 {
		data["connection_reads"] = recent
	}
	return nil
}
