package service

import (
	"context"
	"database/sql"
)

// Keep the session tag and join keys inside the snapshot. Each row describes
// one ingress cohort; an absent visitor protocol is never filled from origin HTTP.
type ingressObservation struct {
	ResponseModel  int      `json:"response_changes"`
	KnownResponses int      `json:"known_responses"`
	CDN            string   `json:"cdn"`
	Node           string   `json:"node"`
	HTTP           string   `json:"http"`
	TLS            string   `json:"tls"`
	Origin         string   `json:"origin"`
	Large          bool     `json:"large"`
	Requests       int      `json:"requests"`
	Failures       int      `json:"non_200"`
	Timed          int      `json:"timed"`
	MeanMS         *float64 `json:"mean_ms"`
	Slow           int      `json:"slow"`
	Users          int      `json:"users"`
	Sessions       int      `json:"sessions"`
	Paired         int      `json:"paired"`
	Delta          *float64 `json:"delta"`
	ToolDelta      *float64 `json:"tool_delta"`
	ShapePairs     int      `json:"shape_pairs"`
	Repeated       *float64 `json:"repeated_pct"`
	CachePairs     int      `json:"cache_pairs"`
	Drops          int      `json:"drops"`
	Account        int      `json:"account_changes"`
	Model          int      `json:"model_changes"`
	Route          int      `json:"route_changes"`
	Tools          int      `json:"tool_changes"`
	KnownTools     int      `json:"known_tools"`
}

func addObservations(ctx context.Context, conn *sql.Conn, result *DiagnosticsResult) error {
	var available bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='observations')").Scan(&available); err != nil || !available {
		return err
	}
	rows, err := conn.QueryContext(ctx, `
 SELECT o.cdn,o.node,coalesce(v.protocol,o.visitor_http),coalesce(v.tls,o.visitor_tls),n.protocol,o.large,
 count(*),count(*) FILTER(WHERE n.status!=200),count(u.read_ms),avg(u.read_ms),count(*) FILTER(WHERE u.read_ms>=30000),
 count(DISTINCT u.user_tag),count(DISTINCT o.session_tag),count(o.delta),avg(o.delta),avg(o.tool_delta),
 count(o.repeated),100.0*sum(o.repeated)/sum(o.bytes) FILTER(WHERE o.repeated IS NOT NULL),
 count(*) FILTER(WHERE o.previous_bp IS NOT NULL AND o.cache_bp IS NOT NULL),
 count(*) FILTER(WHERE o.previous_bp>=9000 AND o.cache_bp<5000),
 count(*) FILTER(WHERE o.previous_bp>=9000 AND o.cache_bp<5000 AND o.account_changed),
 count(*) FILTER(WHERE o.previous_bp>=9000 AND o.cache_bp<5000 AND o.model_changed),
 count(*) FILTER(WHERE o.previous_bp>=9000 AND o.cache_bp<5000 AND o.route_changed),
 count(*) FILTER(WHERE o.previous_bp>=9000 AND o.cache_bp<5000 AND o.tools_changed),
 count(o.tools_changed) FILTER(WHERE o.previous_bp>=9000 AND o.cache_bp<5000),
 count(*) FILTER(WHERE o.previous_bp>=9000 AND o.cache_bp<5000 AND o.response_model_changed),
 count(o.response_model_changed) FILTER(WHERE o.previous_bp>=9000 AND o.cache_bp<5000),min(o.at)
 FROM observations o JOIN network n ON n.event_tag=o.event_tag AND n.at=o.at
 LEFT JOIN uploads u ON u.event_tag=o.event_tag AND u.at=o.at
 LEFT JOIN visitor_export v ON o.cdn='dooki' AND v.edge_tag=o.edge_tag
 WHERE o.at>=? AND o.at<? GROUP BY 1,2,3,4,5,6 ORDER BY 6 DESC,7 DESC,1,2,3,4,5`, result.Start, result.End)
	if err != nil {
		return err
	}
	defer rows.Close()
	var list []ingressObservation
	for rows.Next() {
		var v ingressObservation
		var first int64
		if err = rows.Scan(&v.CDN, &v.Node, &v.HTTP, &v.TLS, &v.Origin, &v.Large, &v.Requests, &v.Failures, &v.Timed, &v.MeanMS, &v.Slow, &v.Users, &v.Sessions, &v.Paired, &v.Delta, &v.ToolDelta, &v.ShapePairs, &v.Repeated, &v.CachePairs, &v.Drops, &v.Account, &v.Model, &v.Route, &v.Tools, &v.KnownTools, &v.ResponseModel, &v.KnownResponses, &first); err != nil {
			return err
		}
		if result.ObservationStart == 0 || first < result.ObservationStart {
			result.ObservationStart = first
		}
		list = append(list, v)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(list) > 0 {
		result.Observations = list
	}
	return nil
}
