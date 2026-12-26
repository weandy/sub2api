package service

import (
	"context"
	"database/sql"

	"github.com/tidwall/gjson"
)

type startupStats struct {
	Samples       int                         `json:"samples"`
	WithHeartbeat int                         `json:"with_heartbeat"`
	LongGaps      map[string]int              `json:"long_gaps_after"`
	Metrics       map[string]map[string]int64 `json:"metrics"`
	values        map[string][]int64
}

func (s *startupStats) record(data gjson.Result) {
	s.Samples++
	for _, key := range []string{"frame", "created", "progress", "heartbeat", "reasoning", "tool", "text", "visible", "flush", "max_gap_ms"} {
		if v := data.Get(key); v.Type == gjson.Number {
			s.values[key] = append(s.values[key], v.Int())
		}
	}
	if data.Get("heartbeats").Int() > 0 {
		s.WithHeartbeat++
	}
	if data.Get("max_gap_ms").Int() >= 5000 {
		switch after := data.Get("after").String(); after {
		case "created", "progress", "heartbeat", "reasoning", "tool", "other":
			s.LongGaps[after]++
		}
	}
}

type sizeComparison struct {
	Small   int                         `json:"small"`
	Large   int                         `json:"large"`
	Pairs   int                         `json:"pairs"`
	Users   int                         `json:"users"`
	Slower  int                         `json:"slower"`
	Evicted int                         `json:"evicted"`
	Metrics map[string]map[string]int64 `json:"metrics"`
}

type sizeSample struct {
	at, size, input, uncached, wait int64
}

func similarTokens(a, b, percent int64) bool {
	// Use the smaller count as denominator. Only zero matches zero.
	if a > b {
		a, b = b, a
	}
	return b*100 <= a*(100+percent)
}

type sizeMatcher struct {
	sizeComparison
	users   map[string]bool
	values  map[string][]int64
	pending [2][]sizeSample
}

// Match the nearest eligible earlier completion, in either size order. Bound
// the search even for a busy client reusing one session for parallel calls.
func (m *sizeMatcher) record(user string, cur sizeSample) {
	side := 0
	if cur.size > 10_000_000 {
		side = 1
		m.Large++
	} else {
		m.Small++
	}
	for i, q := range m.pending {
		for len(q) > 0 && cur.at-q[0].at > 1800 {
			q = q[1:]
		}
		m.pending[i] = q
	}
	q := m.pending[1-side]
	for i := len(q) - 1; i >= 0; i-- {
		prev := q[i]
		if !similarTokens(prev.input, cur.input, 10) || !similarTokens(prev.uncached, cur.uncached, 30) {
			continue
		}
		m.pending[1-side] = append(q[:i], q[i+1:]...)
		small, large := prev, cur
		if side == 0 {
			small, large = cur, prev
		}
		m.Pairs++
		m.users[user] = true
		if large.wait > small.wait {
			m.Slower++
		}
		m.values["small_ms"] = append(m.values["small_ms"], small.wait)
		m.values["large_ms"] = append(m.values["large_ms"], large.wait)
		m.values["change_ms"] = append(m.values["change_ms"], large.wait-small.wait)
		m.values["bytes"] = append(m.values["bytes"], large.size-small.size)
		return
	}
	if len(m.pending[side]) == 256 {
		m.pending[side] = m.pending[side][1:]
		m.Evicted++
	}
	m.pending[side] = append(m.pending[side], cur)
}

func addWaitDetails(ctx context.Context, conn *sql.Conn, result *DiagnosticsResult, account []byte, scopes map[string]*waitScope) error {
	var available bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='wait_details')").Scan(&available); err != nil || !available {
		return err
	}
	// The private comparison tag binds the session, API key, endpoint,
	// account, models, upstream route, efforts, tiers and streaming mode.
	query := `SELECT w.is_large,d.startup,d.comparison_tag,u.user_tag,w.account_tag,
		o.cdn,o.node,n.protocol,d.at,o.bytes,d.input_tokens,f.uncached,json_extract(t.phases,'$.wait_byte')
		FROM wait_details d JOIN workloads w USING(at,event_tag) JOIN transfers t USING(at,event_tag)
		LEFT JOIN wait_factors f USING(at,event_tag) LEFT JOIN uploads u USING(at,event_tag)
		LEFT JOIN network n USING(at,event_tag) LEFT JOIN observations o USING(at,event_tag)
		WHERE d.at>=? AND d.at<? AND json_type(t.phases,'$.wait_byte')='integer'`
	args := []any{result.Start, result.End}
	if account != nil {
		query += " AND w.account_tag=?"
		args = append(args, account)
	}
	query += " ORDER BY d.comparison_tag,u.user_tag,w.account_tag,o.cdn,o.node,n.protocol,d.at,d.event_tag"
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for _, scope := range scopes {
		scope.Startup = &startupStats{LongGaps: map[string]int{}, values: map[string][]int64{}}
	}
	m := sizeMatcher{users: map[string]bool{}, values: map[string][]int64{}}
	var prior [6]string
	for rows.Next() {
		var large bool
		var raw, tag, user, acct []byte
		var cdn, node, protocol sql.NullString
		var size, input, uncached sql.NullInt64
		var at, wait int64
		if err := rows.Scan(&large, &raw, &tag, &user, &acct, &cdn, &node, &protocol, &at, &size, &input, &uncached, &wait); err != nil {
			return err
		}
		if len(raw) > 0 {
			data := gjson.ParseBytes(raw)
			scopes["all"].Startup.record(data)
			if large {
				scopes["large"].Startup.record(data)
			}
		}
		if len(tag) == 0 || len(user) == 0 || len(acct) == 0 || node.String == "" || cdn.String == "" || cdn.String == "unknown" ||
			protocol.String == "" || protocol.String == "unknown" || size.Int64 <= 0 || input.Int64 <= 0 ||
			!uncached.Valid || uncached.Int64 < 0 || uncached.Int64 > input.Int64 {
			continue
		}
		key := [6]string{string(tag), string(user), string(acct), cdn.String, node.String, protocol.String}
		if prior != key {
			m.pending = [2][]sizeSample{}
			prior = key
		}
		m.record(key[1], sizeSample{at, size.Int64, input.Int64, uncached.Int64, wait})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, scope := range scopes {
		scope.Startup.Metrics = stageDistribution(scope.Startup.values, false)
		scope.Startup.values = nil
	}
	m.Users = len(m.users)
	m.Metrics = stageDistribution(m.values, false)
	scopes["large"].Pairs = &m.sizeComparison
	return nil
}
