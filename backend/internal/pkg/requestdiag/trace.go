// Package requestdiag collects bounded HTTP Responses timings and size buckets.
// It never retains request/response buffers or records dynamic field names.
package requestdiag

import (
	"context"
	"io"
	"math/rand/v2"
	"sync"
	"time"
)

type traceKey struct{}

type Trace struct {
	endpoint      string
	profile       executionProfile
	admission     accountAdmission
	responseModel uint64
	session       string
	sample        *inputSample
	model         uint64
	cache         *int
	start         time.Time
	sampleShape   bool
	shapeSeen     bool
	largeRate     float64
	draw          float64
	decoded       int
	declared      int64
	mu            sync.Mutex
	report        Report
	writeTime     time.Duration
	requestDone   <-chan struct{}
}

type Report struct {
	Session      *SessionObservation `json:"session,omitempty"`
	Workload     *Workload           `json:"workload,omitempty"`
	Quality      Quality             `json:"quality"`
	Encoding     string              `json:"encoding"`
	Declared     string              `json:"declared_size,omitempty"`
	Wire         string              `json:"wire_size,omitempty"`
	Decoded      string              `json:"decoded_size,omitempty"`
	BodyError    string              `json:"body_error,omitempty"`
	Progress     *BodyProgress       `json:"body_progress,omitempty"`
	Stream       *bool               `json:"stream,omitempty"`
	AuditSize    string              `json:"audit_size,omitempty"`
	Durations    map[string]int64    `json:"durations_ms"`
	Offsets      map[string]int64    `json:"offsets_ms"`
	Attempts     []Attempt           `json:"attempts,omitempty"`
	Sends        int                 `json:"sends"`
	Structure    *Structure          `json:"structure,omitempty"`
	ShapeTrigger string              `json:"shape_trigger,omitempty"`
	ShapeStatus  string              `json:"shape_status,omitempty"`
	ShapeRate    float64             `json:"shape_rate,omitempty"`
	Shape        map[string]Bucket   `json:"shape,omitempty"`
	Canceled     bool                `json:"canceled,omitempty"`
	LogRate      float64             `json:"log_rate"`
}

func Begin(ctx context.Context, encoding string, sampleShape bool, largeRate float64) (context.Context, *Trace) {
	d := &Trace{
		start:       time.Now(),
		requestDone: ctx.Done(),
		sampleShape: sampleShape,
		largeRate:   largeRate,
		draw:        rand.Float64(),
		report: Report{
			Encoding:  encoding,
			Durations: make(map[string]int64),
			Offsets:   make(map[string]int64),
		},
	}
	return context.WithValue(ctx, traceKey{}, d), d
}

func From(ctx context.Context) *Trace {
	if ctx == nil {
		return nil
	}
	d, _ := ctx.Value(traceKey{}).(*Trace)
	return d
}

func (d *Trace) Start() time.Time {
	if d == nil {
		return time.Time{}
	}
	return time.Now()
}

// Add sums completed spans, including repeated account selections.
func (d *Trace) Add(stage string, start time.Time) {
	if d == nil {
		return
	}
	elapsed := time.Since(start).Milliseconds()
	d.mu.Lock()
	d.report.Durations[stage] += elapsed
	d.mu.Unlock()
}

// Mark keeps only the first occurrence, measured from the middleware entry.
func (d *Trace) Mark(event string) {
	if d != nil {
		d.MarkAt(event, time.Now())
	}
}

// MarkAt preserves the observation time of filtered SSE heartbeats.
func (d *Trace) MarkAt(event string, at time.Time) {
	if d == nil {
		return
	}
	d.mu.Lock()
	// Freeze the last milestone before advancing it, even when an upstream
	// drain continues on a detached context after the client has gone.
	select {
	case <-d.requestDone:
		d.disconnectLocked()
	default:
	}
	if _, ok := d.report.Offsets[event]; !ok {
		d.report.Offsets[event] = at.Sub(d.start).Milliseconds()
	}
	d.mu.Unlock()
}

// DeclareLength captures the original wire length even on early rejection.
func (d *Trace) DeclareLength(length int64) {
	d.declared = length
	if length > 0 {
		d.report.Declared = sizeBucket(int(min(length, 20_000_001)))
	}
}

type BodyProgress struct {
	ReadStartMS     int64            `json:"read_start_unix_ms,omitempty"`
	Stalls          []UploadStall    `json:"stalls,omitempty"`
	Curve           map[string]int64 `json:"curve,omitempty"`
	ReceivedBytes   int64            `json:"body_received_bytes"`
	CompletionRatio *float64         `json:"body_completion_ratio,omitempty"`
	Complete        bool             `json:"complete"`
	MaxGapMS        int64            `json:"body_max_gap_ms"`
	Stalls1s        int              `json:"body_stall_1s_count"`
	Stalls5s        int              `json:"body_stall_5s_count"`
	Stalls10s       int              `json:"body_stall_10s_count"`
	TailWaitMS      int64            `json:"tail_wait_ms"`
}

var milestones = [...]struct {
	bytes int64
	name  string
}{
	{1_000_000, "body_1mb"},
	{5_000_000, "body_5mb"},
	{10_000_000, "body_10mb"},
	{15_000_000, "body_15mb"},
	{20_000_000, "body_20mb"},
}

// Measure the original stream only. Wrapping PrereadBody would defeat its
// zero-copy path. EOF precedes the contiguous allocation and decompression.
type Reader struct {
	segment  uploadPoint
	timeline []UploadStall
	curve    uploadCurve
	Source   io.Reader
	Trace    *Trace
	start    time.Time
	lastData time.Time
	next     int
	progress BodyProgress
	end      time.Time
}

func (r *Reader) Read(p []byte) (int, error) {
	if r.start.IsZero() {
		r.start = time.Now()
		r.Trace.Mark("read_begin")
	}
	n, err := r.Source.Read(p)
	now := time.Now()
	if n > 0 {
		r.observe(n, now)
	}
	if err != nil {
		r.end = now
		if err == io.EOF {
			r.Trace.Mark("body_eof")
			r.progress.Complete = r.Trace.declared <= 0 || r.progress.ReceivedBytes == r.Trace.declared
		}
	}
	return n, err
}

// Count gaps between positive reads. Track the initial and terminal waits
// separately, so a final read that times out is visible without a next byte.
func (r *Reader) observe(n int, now time.Time) {
	p := &r.progress
	if r.lastData.IsZero() {
		r.segment = uploadPoint{now.Sub(r.start), int64(n)}
		r.Trace.report.Offsets["first_data"] = now.Sub(r.Trace.start).Milliseconds()
	} else {
		gap := now.Sub(r.lastData)
		r.curve.gap(gap)
		p.MaxGapMS = max(p.MaxGapMS, gap.Milliseconds())
		if gap >= time.Second {
			if r.Trace.declared <= 0 || r.Trace.declared > 10_000_000 {
				before := r.closeSegment()
				if len(r.timeline) < 32 {
					r.timeline = append(r.timeline, UploadStall{
						OffsetMS: r.lastData.Sub(r.start).Milliseconds(), DurationMS: gap.Milliseconds(),
						AtBytes: p.ReceivedBytes, BeforeKBps: before,
					})
				}
				r.segment = uploadPoint{now.Sub(r.start), p.ReceivedBytes + int64(n)}
			}
			p.Stalls1s++
		}
		if gap >= 5*time.Second {
			p.Stalls5s++
		}
		if gap >= 10*time.Second {
			p.Stalls10s++
		}
	}
	r.lastData = now
	p.ReceivedBytes += int64(n)
	r.curve.observe(r.start, now, p.ReceivedBytes, r.Trace.declared)
	for r.next < len(milestones) && p.ReceivedBytes >= milestones[r.next].bytes {
		r.Trace.report.Durations[milestones[r.next].name] = now.Sub(r.start).Milliseconds()
		r.next++
	}
}

func (r *Reader) Finish() {
	if r.start.IsZero() {
		return
	}
	if r.end.IsZero() {
		r.end = time.Now()
	}
	d := r.Trace
	p := r.progress
	if d.declared > 0 {
		ratio := float64(p.ReceivedBytes) / float64(d.declared)
		p.CompletionRatio = &ratio
	}
	last := r.lastData
	if last.IsZero() {
		last = r.start
	}
	p.TailWaitMS = r.end.Sub(last).Milliseconds()
	if max(d.declared, p.ReceivedBytes) > 10_000_000 {
		r.closeSegment()
		p.ReadStartMS = r.start.UnixMilli()
		p.Stalls = r.timeline
		p.Curve = r.curve.metrics(r.start, last, p.ReceivedBytes, p.Complete)
		if first, ok := d.report.Offsets["first_data"]; ok {
			p.Curve["first_data_ms"] = max(0, first-d.report.Offsets["read_begin"])
		}
	}
	d.report.Progress = &p
	d.report.Wire = sizeBucket(int(p.ReceivedBytes))
	d.report.Durations["body_read"] = r.end.Sub(r.start).Milliseconds()
	d.report.Durations["body_assemble"] = time.Since(r.end).Milliseconds()
}

// BodyFailed accepts only a fixed category from httputil, never error text.
func (d *Trace) BodyFailed(category string) {
	d.report.BodyError = category
}

func (d *Trace) Decoded(n int) {
	if d == nil {
		return
	}
	d.decoded = n
	d.report.Decoded = sizeBucket(n)
	d.Mark("decoded")
}

func (d *Trace) AuditInput(n int, stream bool) {
	if d == nil {
		return
	}
	d.report.AuditSize = sizeBucket(n)
	d.report.Stream = &stream
	d.Mark("audit_begin")
}

// Finish runs after the request handler returns. HTTP callbacks publish only
// completed snapshots, so late transport callbacks cannot mutate a log entry.
func (d *Trace) Finish(status int, canceled bool) (Report, bool) {
	return d.FinishForAccount(status, canceled, 0)
}

func (d *Trace) FinishForAccount(status int, canceled bool, account int64) (Report, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := &d.report
	r.Canceled = canceled
	q := &r.Quality
	if canceled || r.BodyError == "client_disconnect" {
		d.disconnectLocked()
	}
	if q.Terminal == "" {
		q.Terminal = "unknown"
		if r.Stream != nil && !*r.Stream {
			q.Terminal = "non_stream"
		}
	}
	if status == 200 {
		d.observeSession(account)
	}
	r.Durations["total"] = time.Since(d.start).Milliseconds()
	r.LogRate = 0.01
	size := max(d.declared, int64(d.decoded))
	if r.Progress != nil {
		size = max(size, r.Progress.ReceivedBytes)
	}
	if size > 5_000_000 {
		r.LogRate = 0.10
	}
	// One uniform draw ensures shape samples are a subset of the timing logs.
	r.LogRate = max(r.LogRate, r.ShapeRate)
	if size > 10_000_000 || r.BodyError != "" || (r.Progress != nil && !r.Progress.Complete) {
		r.LogRate = 1
	}
	if r.ShapeTrigger == "failure" || status >= 400 || canceled || r.Sends > 1 || q.Disconnect != "" || q.Gaps5s > 0 || q.MaxWriteMS >= 1000 {
		r.LogRate = 1
	}
	switch q.Terminal {
	case "failed", "incomplete", "eof", "error", "canceled", "timeout":
		r.LogRate = 1
	}
	for stage, elapsed := range r.Durations {
		// A long answer alone does not indicate slow time to first output.
		if stage != "total" && elapsed >= 8000 {
			r.LogRate = 1
		}
	}
	for _, event := range []string{"forward", "first_frame", "first_semantic", "first_text", "first_tool", "first_write", "first_flush", "first_visible_output", "first_content_flush"} {
		if r.Offsets[event] >= 8000 {
			r.LogRate = 1
		}
	}
	for _, attempt := range r.Attempts {
		if attempt.ElapsedMS >= 8000 || attempt.Status == 0 || attempt.WriteError || attempt.Connections > 1 {
			r.LogRate = 1
		}
	}
	return *r, d.draw < r.LogRate
}
