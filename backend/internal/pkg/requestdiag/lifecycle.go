package requestdiag

import "time"

// Quality describes the last SSE attempt. Downstream observations span the
// request, including heartbeats while waiting for a slot or retrying.
type Quality struct {
	Startup            *StreamStartup `json:"startup,omitempty"`
	Terminal           string         `json:"terminal_state"`
	Disconnect         string         `json:"disconnect_stage,omitempty"`
	Keepalives         int            `json:"keepalive_count"`
	UpstreamKeepalives int            `json:"upstream_keepalive_count"`
	MaxGapMS           *int64         `json:"max_content_gap_ms,omitempty"`
	Gaps5s             int            `json:"content_gap_5s_count"`
	WriteMS            int64          `json:"downstream_write_ms"`
	MaxWriteMS         int64          `json:"max_downstream_write_ms"`
	TokensPerSecond    *float64       `json:"output_tokens_per_second,omitempty"`
}

// StreamStartup tracks observations through the first text or tool output.
// After is a fixed class, never an upstream event name or payload.
type StreamStartup struct {
	Heartbeats int    `json:"heartbeats"`
	MaxGapMS   *int64 `json:"max_gap_ms,omitempty"`
	Frame      bool   `json:"frame"`
	Reasoning  bool   `json:"reasoning"`
	Text       bool   `json:"text"`
	Tool       bool   `json:"tool"`
	After      string `json:"after,omitempty"`
}

func (d *Trace) StreamStartup(v StreamStartup) {
	d.mu.Lock()
	d.report.Quality.Startup = &v
	d.mu.Unlock()
}

// StreamResult only accepts fixed states from the SSE handler. A subsequent
// attempt replaces its predecessor's outcome, never its observed write cost.
func (d *Trace) StreamResult(state string, last time.Time, maxGap time.Duration, hasGap bool, gaps, heartbeats int, rate *float64, disconnected bool) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	q := &d.report.Quality
	q.Terminal = state
	if !last.IsZero() {
		d.report.Offsets["last_content"] = last.Sub(d.start).Milliseconds()
	}
	q.MaxGapMS = nil
	if hasGap {
		ms := maxGap.Milliseconds()
		q.MaxGapMS = &ms
	}
	q.Gaps5s = gaps
	q.UpstreamKeepalives = heartbeats
	q.TokensPerSecond = rate
	if disconnected {
		d.disconnectLocked()
	}
}

func (d *Trace) disconnectLocked() {
	q := &d.report.Quality
	if q.Disconnect != "" {
		return
	}
	q.Disconnect = "entry"
	for _, key := range []string{"first_content_flush", "first_visible_output", "first_frame", "forward", "body_eof", "read_begin"} {
		if _, ok := d.report.Offsets[key]; ok {
			q.Disconnect = key
			return
		}
	}
}

// Measure time inside downstream writes and flushes, including sub-ms calls.
func (d *Trace) Downstream(start time.Time, keepalive, failed bool) {
	elapsed := time.Since(start)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.writeTime += elapsed
	q := &d.report.Quality
	q.WriteMS = d.writeTime.Milliseconds()
	q.MaxWriteMS = max(q.MaxWriteMS, elapsed.Milliseconds())
	if keepalive {
		q.Keepalives++
	}
	if failed {
		d.disconnectLocked()
	}
}

// Compact reuses offsets measured on the detailed path. Keep zeroes distinct
// from absent events. Per-attempt intervals are only comparable for one send.
func (r Report) Compact() map[string]any {
	out := map[string]any{"total": r.Durations["total"], "sends": r.Sends, "quality": r.Quality}
	for _, name := range []string{"body_eof", "forward", "first_created", "first_progress", "first_heartbeat", "first_frame", "first_flush", "first_text", "first_tool", "first_reasoning", "first_visible_output", "first_content_flush", "last_content"} {
		if v, ok := r.Offsets[name]; ok {
			out[name] = v
		}
	}
	if p := r.Progress; p != nil && p.Complete && p.ReceivedBytes > 0 {
		out["body_received_bytes"] = p.ReceivedBytes
	}
	if r.Session != nil {
		out["session"] = r.Session
	}
	if r.Workload != nil {
		out["workload"] = r.Workload
	}
	if r.Sends == 1 && len(r.Attempts) == 1 {
		a := r.Attempts[0]
		out["send"] = a.StartMS
		if a.Status != 0 {
			out["header"] = a.StartMS + a.ElapsedMS
		}
		if a.WriteMS != nil {
			out["write"] = *a.WriteMS
		}
		if a.WaitHeaderMS != nil {
			out["wait_header"] = *a.WaitHeaderMS
			if a.ConnectMS != nil {
				out["connect"] = *a.ConnectMS
			}
			if a.WaitByteMS != nil && a.HeaderReadMS != nil {
				out["wait_byte"] = *a.WaitByteMS
				out["header_read"] = *a.HeaderReadMS
			}
		}
	}
	return out
}
