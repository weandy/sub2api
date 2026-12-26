package service

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

type AccessFilter struct {
	Host    string
	Origin  string
	Traffic string
	Size    string
	Before  string
}

type accessEntry struct {
	ID         int64  `json:"id"`
	At         int64  `json:"at"`
	Host       string `json:"host"`
	CDN        string `json:"cdn"`
	IP         string `json:"client_ip"`
	Country    string `json:"country"`
	Province   string `json:"province"`
	City       string `json:"city"`
	ISP        string `json:"isp"`
	ASN        int64  `json:"asn"`
	Automation bool   `json:"automation"`
	Size       string `json:"size"`
	Status     int    `json:"status"`
	ReadMS     *int64 `json:"read_ms"`
	VisibleMS  *int64 `json:"visible_ms"`
}

type accessPage struct {
	Entries []accessEntry `json:"entries"`
	Next    string        `json:"next,omitempty"`
}

var errAccessCursor = errors.New("access log cursor expired")

func endpointHosts(ctx context.Context, conn *sql.Conn, start, end int64, log bool, userKey []byte) ([]string, error) {
	query := "SELECT DISTINCT host FROM sources WHERE source!='historical' AND host!='' AND at>=? AND at<?"
	args := []any{start, end}
	if log {
		query = "SELECT DISTINCT host FROM entries WHERE host!='' AND at>=? AND at<?"
	} else if userKey != nil {
		query += " AND user_tag=?"
		args = append(args, userKey)
	}
	rows, err := conn.QueryContext(ctx, query+" ORDER BY host", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hosts := []string{}
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, err
		}
		hosts = append(hosts, host)
	}
	return hosts, rows.Err()
}

func readAccessLog(ctx context.Context, conn *sql.Conn, start, end int64, filter AccessFilter) (*accessPage, error) {
	var epoch string
	if err := conn.QueryRowContext(ctx, "SELECT epoch FROM main.log_identity").Scan(&epoch); err != nil {
		return nil, err
	}
	query := `SELECT id,at,host,cdn,client_ip,country,province,city,isp,asn,
 automation,size,status,read_ms,visible_ms FROM entries WHERE at>=? AND at<?`
	args := []any{start, end}
	if filter.Host != "" {
		query += " AND host=?"
		args = append(args, filter.Host)
	}
	if filter.Origin == "unknown" {
		query += " AND client_ip=''"
	} else if filter.Origin != "" {
		query += " AND client_ip!='' AND cdn=?"
		args = append(args, filter.Origin)
	}
	if filter.Traffic != "" && filter.Traffic != "all" {
		query += " AND automation=?"
		args = append(args, filter.Traffic == "automation")
	}
	if filter.Size != "" {
		query += " AND size=?"
		args = append(args, filter.Size)
	}
	// The anchor must still belong to the same window and filters after replay.
	if filter.Before != "" {
		identity, rawID, ok := strings.Cut(filter.Before, ".")
		id, err := strconv.ParseInt(rawID, 10, 64)
		if !ok || identity != epoch || err != nil || id <= 0 {
			return nil, errAccessCursor
		}
		var at int64
		anchor := "SELECT at FROM (" + query + " AND id=?)"
		err = conn.QueryRowContext(ctx, anchor, append(args, id)...).Scan(&at)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errAccessCursor
		}
		if err != nil {
			return nil, err
		}
		query += " AND (at,id)<(?,?)"
		args = append(args, at, id)
	}
	rows, err := conn.QueryContext(ctx, query+" ORDER BY at DESC,id DESC LIMIT 51", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := &accessPage{Entries: []accessEntry{}}
	for rows.Next() {
		if len(page.Entries) == 50 {
			page.Next = epoch + "." + strconv.FormatInt(page.Entries[49].ID, 10)
			break
		}
		var e accessEntry
		if err := rows.Scan(&e.ID, &e.At, &e.Host, &e.CDN, &e.IP, &e.Country, &e.Province, &e.City, &e.ISP,
			&e.ASN, &e.Automation, &e.Size, &e.Status, &e.ReadMS, &e.VisibleMS); err != nil {
			return nil, err
		}
		page.Entries = append(page.Entries, e)
	}
	return page, rows.Err()
}
