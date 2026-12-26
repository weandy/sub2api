package service

import (
	"context"
	"database/sql"
)

// The summary includes only matched observations since the collection upgrade.
// Keep the legacy overview available until the first new snapshot is published.
func addLifecycle(ctx context.Context, conn *sql.Conn, result *DiagnosticsResult, restricted bool) error {
	var exists bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='lifecycle')").Scan(&exists); err != nil || !exists {
		return err
	}
	rows, err := conn.QueryContext(ctx, `SELECT status,app_status,
        json_extract(data,'$.terminal_state'),json_extract(data,'$.disconnect_stage'),
        json_extract(data,'$.body_read'),json_extract(data,'$.wait_header'),
        json_extract(data,'$.connect'),json_extract(data,'$.wait_byte'),json_extract(data,'$.header_read'),
        json_extract(data,'$.header_to_frame'),json_extract(data,'$.frame_to_visible'),
        json_extract(data,'$.first_frame'),json_extract(data,'$.first_flush'),
        json_extract(data,'$.first_visible_output'),json_extract(data,'$.first_content_flush'),
        json_extract(data,'$.max_content_gap_ms'),json_extract(data,'$.downstream_write_ms'),
        json_extract(data,'$.total')
        FROM lifecycle WHERE at>=? AND at<?`, result.Start, result.End)
	if err != nil {
		return err
	}
	defer rows.Close()
	names := []string{"body_read", "wait_header", "connect", "wait_byte", "header_read", "header_to_frame", "frame_to_visible", "first_frame", "first_flush", "first_visible_output", "first_content_flush", "max_content_gap_ms", "downstream_write_ms", "total"}
	fields := make([]sql.NullInt64, len(names))
	var status, appStatus, matched int
	var terminal, disconnect sql.NullString
	dest := []any{&status, &appStatus, &terminal, &disconnect}
	for i := range fields {
		dest = append(dest, &fields[i])
	}
	stages := map[string][]int64{}
	terminals := map[string]int{}
	disconnects := map[string]int{}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		matched++
		switch terminal.String {
		case "completed", "done", "non_stream", "incomplete", "failed", "timeout", "error", "eof", "canceled", "unknown":
			terminals[terminal.String]++
		}
		switch disconnect.String {
		case "entry", "read_begin", "body_eof", "forward", "first_frame", "first_visible_output", "first_content_flush":
			disconnects[disconnect.String]++
		}
		if status != 200 || appStatus != 200 {
			continue
		}
		for i, value := range fields {
			if value.Valid {
				stages[names[i]] = append(stages[names[i]], value.Int64)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if matched == 0 || (restricted && matched < 5) {
		return nil
	}
	if restricted {
		for _, counts := range []map[string]int{terminals, disconnects} {
			for key, n := range counts {
				if n < 5 {
					delete(counts, key)
				}
			}
		}
	}
	result.Data.(map[string]any)["lifecycle"] = map[string]any{
		"matched": matched, "terminal_states": terminals, "disconnect_stages": disconnects,
		"http_200_stages": stageDistribution(stages, restricted),
	}
	return nil
}
