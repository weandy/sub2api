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
	start       time.Time
	sampleShape bool
	largeRate   float64
	draw        float64
	decoded     int
	mu          sync.Mutex
	report      Report
}

type Report struct {
	Encoding    string            `json:"encoding"`
	Wire        string            `json:"wire_size,omitempty"`
	Decoded     string            `json:"decoded_size,omitempty"`
	BodyError   string            `json:"body_error,omitempty"`
	Stream      *bool             `json:"stream,omitempty"`
	AuditSize   string            `json:"audit_size,omitempty"`
	Durations   map[string]int64  `json:"durations_ms"`
	Offsets     map[string]int64  `json:"offsets_ms"`
	Attempts    []Attempt         `json:"attempts,omitempty"`
	Sends       int               `json:"sends"`
	ShapeStatus string            `json:"shape_status,omitempty"`
	ShapeRate   float64           `json:"shape_rate,omitempty"`
	Shape       map[string]Bucket `json:"shape,omitempty"`
	Canceled    bool              `json:"canceled,omitempty"`
	LogRate     float64           `json:"log_rate"`
}

func Begin(ctx context.Context, encoding string, sampleShape bool, largeRate float64) (context.Context, *Trace) {
	d := &Trace{
		start:       time.Now(),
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
	if d == nil {
		return
	}
	d.mu.Lock()
	if _, ok := d.report.Offsets[event]; !ok {
		d.report.Offsets[event] = time.Since(d.start).Milliseconds()
	}
	d.mu.Unlock()
}

// Measure the original stream only. Wrapping PrereadBody would defeat its
// zero-copy path. EOF precedes the contiguous allocation and decompression.
type Reader struct {
	Source io.Reader
	Trace  *Trace
	start  time.Time
	bytes  int
	end    time.Time
}

func (r *Reader) Read(p []byte) (int, error) {
	if r.start.IsZero() {
		r.start = time.Now()
		r.Trace.Mark("read_begin")
	}
	n, err := r.Source.Read(p)
	if n > 0 && r.bytes == 0 {
		r.Trace.Mark("first_data")
	}
	r.bytes += n
	if err != nil {
		r.end = time.Now()
		if err == io.EOF {
			r.Trace.Mark("body_eof")
		}
	}
	return n, err
}

func (r *Reader) Finish() {
	if r.start.IsZero() {
		return
	}
	if r.end.IsZero() {
		r.end = time.Now()
	}
	d := r.Trace
	d.report.Wire = sizeBucket(r.bytes)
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
	d.mu.Lock()
	defer d.mu.Unlock()
	r := &d.report
	r.Canceled = canceled
	r.Durations["total"] = time.Since(d.start).Milliseconds()
	r.LogRate = 0.01
	if d.decoded > 10_000_000 {
		r.LogRate = 0.25
	}
	// One uniform draw ensures shape samples are a subset of the timing logs.
	r.LogRate = max(r.LogRate, r.ShapeRate)
	if status >= 500 || status == 408 || canceled || r.Sends > 1 {
		r.LogRate = 1
	}
	for stage, elapsed := range r.Durations {
		// A long answer alone does not indicate slow time to first output.
		if stage != "total" && elapsed >= 8000 {
			r.LogRate = 1
		}
	}
	for _, event := range []string{"forward", "first_frame", "first_semantic", "first_text", "first_tool", "first_write", "first_flush"} {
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
