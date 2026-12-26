package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
)

type sourceDimension struct {
	Host        string `json:"host"`
	CDN         string `json:"cdn"`
	Edge        string `json:"edge"`
	PeerCountry string `json:"peer_country"`
	Source      string `json:"source"`
	Exit        string `json:"exit,omitempty"`
	Country     string `json:"country"`
	Province    string `json:"province"`
	City        string `json:"city"`
	ISP         string `json:"isp"`
	ASN         int64  `json:"asn"`
	Kind        string `json:"kind"`
	Version     int    `json:"version"`
	Category    string `json:"category"`
	Automation  bool   `json:"automation"`
	Size        string `json:"size"`
}

type sourceGroup struct {
	sourceDimension
	First    int64                       `json:"first"`
	Last     int64                       `json:"last"`
	Requests int                         `json:"requests"`
	Errors   int                         `json:"non_200"`
	Slow     int                         `json:"slow"`
	Received int64                       `json:"received"`
	Sent     int64                       `json:"sent"`
	Metrics  map[string]map[string]int64 `json:"metrics"`
	samples  map[string][]int64
}

type sourceReport struct {
	Groups    []*sourceGroup `json:"groups"`
	Requests  int            `json:"requests"`
	Verified  int            `json:"verified"`
	Matched   int            `json:"matched"`
	Switches  int            `json:"switches"`
	Truncated bool           `json:"truncated"`
}

func sourceUserKey(salt []byte, target int64) ([]byte, error) {
	if target <= 0 {
		return nil, errors.New("user ID required")
	}
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte("user:" + strconv.FormatInt(target, 10)))
	return mac.Sum(nil), nil
}

func readAccessSources(ctx context.Context, conn *sql.Conn, start, end int64, userKey []byte, restricted bool, host string) (*sourceReport, error) {
	scoped := userKey != nil
	sessionColumns := "NULL,0"
	if scoped {
		sessionColumns = "session_tag,count(*) OVER (PARTITION BY session_tag,at)"
	}
	category := "category"
	if !hasAccessColumns(ctx, conn, "sources") {
		category = legacyCategory
	}
	query := `SELECT at,host,cdn,edge,peer_country,source,user_tag IS NOT NULL,exit_tag,
 country,province,city,isp,asn,kind,version,automation,size,status,
 read_ms,kbps,visible_ms,received,sent,` + category + "," + sessionColumns + ` FROM sources WHERE at>=? AND at<? AND source!='historical'`
	args := []any{start, end}
	if host != "" {
		query += " AND host=?"
		args = append(args, host)
	}
	if scoped {
		query += " AND user_tag=?"
		args = append(args, userKey)
	}
	rows, err := conn.QueryContext(ctx, query+" ORDER BY at DESC,rowid DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := &sourceReport{Groups: make([]*sourceGroup, 0)}
	groups := make(map[sourceDimension]*sourceGroup)
	categoryCounts := make(map[string]int)
	type point struct {
		at   int64
		exit string
	}
	previous := make(map[string]point)
	for rows.Next() {
		var d sourceDimension
		var at, received, sent int64
		var exit, session []byte
		var simultaneous int
		var status int
		var matched bool
		var read, speed, visible sql.NullInt64
		if err := rows.Scan(&at, &d.Host, &d.CDN, &d.Edge, &d.PeerCountry, &d.Source, &matched, &exit,
			&d.Country, &d.Province, &d.City, &d.ISP, &d.ASN, &d.Kind, &d.Version, &d.Automation, &d.Size,
			&status, &read, &speed, &visible, &received, &sent, &d.Category, &session, &simultaneous); err != nil {
			return nil, err
		}
		result.Requests++
		if matched {
			result.Matched++
		}
		if d.Source == "verified" {
			result.Verified++
		}
		if scoped && len(exit) > 0 {
			// Use a user-scoped alias so two user queries cannot correlate addresses.
			alias := hmac.New(sha256.New, userKey)
			alias.Write(exit)
			d.Exit = hex.EncodeToString(alias.Sum(nil)[:6])
		}
		if scoped && len(session) > 0 {
			id := string(session)
			if simultaneous != 1 || d.Exit == "" || d.Source != "verified" {
				delete(previous, id)
			} else {
				if prev, ok := previous[id]; ok && prev.at-at <= 1800 && prev.exit != d.Exit {
					result.Switches++
				}
				previous[id] = point{at, d.Exit}
			}
		}
		group := groups[d]
		if group == nil {
			// Reserve separate capacity so probes and dashboard traffic cannot evict AI groups.
			if categoryCounts[d.Category] >= 1000 {
				result.Truncated = true
				continue
			}
			group = &sourceGroup{sourceDimension: d, Last: at, samples: make(map[string][]int64)}
			categoryCounts[d.Category]++
			groups[d] = group
			result.Groups = append(result.Groups, group)
		}
		group.First = at
		group.Requests++
		group.Received += received
		group.Sent += sent
		if status != 200 {
			group.Errors++
			continue
		}
		if read.Valid {
			group.samples["read"] = append(group.samples["read"], read.Int64)
			if read.Int64 >= 30000 {
				group.Slow++
			}
		}
		if speed.Valid {
			group.samples["kbps"] = append(group.samples["kbps"], speed.Int64)
		}
		if visible.Valid {
			group.samples["visible"] = append(group.samples["visible"], visible.Int64)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for _, group := range result.Groups {
		group.Metrics = stageDistribution(group.samples, restricted)
		group.samples = nil
		if restricted {
			group.First -= group.First % 300
			group.Last -= group.Last % 300
		}
	}
	slices.SortStableFunc(result.Groups, func(a, b *sourceGroup) int { return b.Requests - a.Requests })
	return result, nil
}
