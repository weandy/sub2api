package service

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
)

type AccessFilter struct {
	Host    string
	Origin  string
	Traffic string
	Size    string
	Before  string
	IP      string
	Path    string
	Status  string
	Region  string
	ISP     string
	ASN     int64
	UserID  int64
}

type accessEntry struct {
	Category   string `json:"category"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	UserID     *int64 `json:"user_id,omitempty,string"`
	DurationMS *int64 `json:"duration_ms"`
	Received   int64  `json:"received"`
	Sent       int64  `json:"sent"`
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
	Total        int64         `json:"total"`
	UniqueIPs    int64         `json:"unique_ips"`
	UniqueUsers  int64         `json:"unique_users"`
	CanViewUsers bool          `json:"can_view_users"`
	Entries      []accessEntry `json:"entries"`
	Next         string        `json:"next,omitempty"`
}

var errAccessCursor = errors.New("access log cursor expired")

const legacyCategory = "CASE WHEN automation=1 THEN 'system' ELSE 'ai' END"

func canReadAccessUsers(ctx context.Context) bool {
	p := adminaccess.RestrictedFromContext(ctx)
	return p == nil || slices.Contains(p.Policy.GlobalPermissions, "ops.diagnostics.access.users")
}

// Permit a rolling upgrade while the previous Responses-only snapshot is still served.
func hasAccessColumns(ctx context.Context, conn *sql.Conn, table string) bool {
	var present bool
	err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name='category')", table).Scan(&present)
	return err == nil && present
}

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
	page := &accessPage{Entries: []accessEntry{}, CanViewUsers: canReadAccessUsers(ctx)}
	columns := "category,method,path,duration_ms,received,sent"
	table := "entries"
	if !hasAccessColumns(ctx, conn, "entries") {
		table = "(SELECT *, " + legacyCategory + " AS category, 'POST' AS method, '/responses' AS path, NULL AS duration_ms, 0 AS received, 0 AS sent, NULL AS user_id FROM entries)"
	}
	userColumn := "NULL"
	if page.CanViewUsers {
		userColumn = "user_id"
	}
	where := " FROM " + table + " WHERE at>=? AND at<?"
	args := []any{start, end}
	if filter.Host != "" {
		where += " AND host=?"
		args = append(args, filter.Host)
	}
	if filter.Origin == "unknown" {
		where += " AND client_ip=''"
	} else if filter.Origin != "" {
		where += " AND client_ip!='' AND cdn=?"
		args = append(args, filter.Origin)
	}
	switch filter.Traffic {
	case "", "all":
	case "business":
		where += " AND category IN ('ai','user')"
	case "automation":
		where += " AND automation=1"
	default:
		where += " AND category=?"
		args = append(args, filter.Traffic)
	}
	if filter.Size != "" {
		where += " AND size=?"
		args = append(args, filter.Size)
	}
	if filter.IP != "" {
		where += " AND client_ip=?"
		args = append(args, filter.IP)
	}
	if filter.UserID != 0 {
		if !page.CanViewUsers {
			return nil, errors.New("access user filter denied")
		}
		where += " AND user_id=?"
		args = append(args, filter.UserID)
	}
	if filter.Path != "" {
		where += " AND instr(path,?)=1"
		args = append(args, filter.Path)
	}
	if filter.Status != "" {
		if strings.HasSuffix(filter.Status, "xx") {
			where += " AND status / 100=?"
			args = append(args, int(filter.Status[0]-'0'))
		} else {
			code, err := strconv.Atoi(filter.Status)
			if err != nil {
				return nil, err
			}
			where += " AND status=?"
			args = append(args, code)
		}
	}
	if filter.Region != "" {
		where += " AND (instr(lower(country),lower(?))>0 OR instr(lower(province),lower(?))>0 OR instr(lower(city),lower(?))>0)"
		args = append(args, filter.Region, filter.Region, filter.Region)
	}
	if filter.ISP != "" {
		where += " AND instr(lower(isp),lower(?))>0"
		args = append(args, filter.ISP)
	}
	if filter.ASN > 0 {
		where += " AND asn=?"
		args = append(args, filter.ASN)
	}
	totals := "SELECT count(*),count(DISTINCT nullif(client_ip,'')),count(DISTINCT " + userColumn + ")" + where
	if err := conn.QueryRowContext(ctx, totals, args...).Scan(&page.Total, &page.UniqueIPs, &page.UniqueUsers); err != nil {
		return nil, err
	}
	query := `SELECT id,at,host,cdn,client_ip,country,province,city,isp,asn,
 automation,size,status,read_ms,visible_ms,` + columns + "," + userColumn + where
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
	for rows.Next() {
		if len(page.Entries) == 50 {
			page.Next = epoch + "." + strconv.FormatInt(page.Entries[49].ID, 10)
			break
		}
		var e accessEntry
		if err := rows.Scan(&e.ID, &e.At, &e.Host, &e.CDN, &e.IP, &e.Country, &e.Province, &e.City, &e.ISP,
			&e.ASN, &e.Automation, &e.Size, &e.Status, &e.ReadMS, &e.VisibleMS,
			&e.Category, &e.Method, &e.Path, &e.DurationMS, &e.Received, &e.Sent, &e.UserID); err != nil {
			return nil, err
		}
		page.Entries = append(page.Entries, e)
	}
	return page, rows.Err()
}
