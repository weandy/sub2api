package requestdiag

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestRequestDiagStallTimeline(t *testing.T) {
	for _, length := range []int64{-1, 10_000_000, 12_000_000} {
		_, d := Begin(context.Background(), "identity", false, 0)
		d.DeclareLength(length)
		start := time.Now().Add(-time.Minute)
		r := Reader{Trace: d, start: start}
		r.observe(1_000_000, start.Add(time.Second))
		r.observe(500_000, start.Add(1500*time.Millisecond))
		chunk := 8_000_000
		if length == 10_000_000 {
			chunk = 7_000_000
		}
		r.observe(chunk, start.Add(6500*time.Millisecond))
		r.observe(1_000_000, start.Add(7*time.Second))
		for i := 1; i <= 33; i++ {
			r.observe(1, start.Add(time.Duration(7+i)*time.Second))
		}
		r.observe(1, r.lastData.Add(time.Millisecond))
		r.end = r.lastData.Add(3 * time.Second)
		r.Finish()
		p := d.report.Progress
		if length == 10_000_000 {
			if len(p.Stalls) != 0 || p.ReadStartMS != 0 {
				t.Fatal("small body")
			}
			continue
		}
		if p.ReadStartMS != start.UnixMilli() || p.Stalls1s != 34 || len(p.Stalls) != 32 || p.Stalls[31].AfterKBps != nil {
			t.Fatalf("unexpected timeline: %+v", p)
		}
		s := p.Stalls[0]
		if s.OffsetMS != 1500 || s.DurationMS != 5000 || s.AtBytes != 1_500_000 || *s.BeforeKBps != 1000 || *s.AfterKBps != 2000 {
			t.Fatalf("unexpected segment: %+v", s)
		}
	}
}

func TestRequestDiagCurve(t *testing.T) {
	_, d := Begin(context.Background(), "identity", false, 0)
	d.DeclareLength(12_000_000)
	start := time.Now().Add(-time.Minute)
	r := Reader{Trace: d, start: start}
	r.observe(100_000, start)
	for i := 1; i <= 119; i++ {
		r.observe(100_000, start.Add(time.Duration(i)*400*time.Millisecond))
	}
	r.end = r.lastData.Add(2 * time.Second)
	r.progress.Complete = true
	r.Finish()
	c := d.report.Progress.Curve
	for k, want := range map[string]int64{"at_256kb_ms": 800, "at_512kb_ms": 2000, "at_25_ms": 11600, "at_50_ms": 23600,
		"at_75_ms": 35600, "at_90_ms": 42800, "first_half_kbps": 254, "second_half_kbps": 250, "tail_kbps": 250,
		"measured_ms": 46800, "slow_ms": 46800, "longest_slow_ms": 46800, "gap_250_1000": 119, "gap_ge1000": 0} {
		if got, ok := c[k]; !ok || got != want {
			t.Errorf("%s got %d want %d", k, got, want)
		}
	}
	if d.report.Progress.TailWaitMS != 2000 {
		t.Fatal("terminal wait")
	}
}

func TestRequestDiagCurvePartialAndThreshold(t *testing.T) {
	start := time.Now()
	var boundary uploadCurve
	boundary.observe(start, start, 1, -1)
	boundary.observe(start, start.Add(time.Second+10*time.Microsecond), 500006, -1)
	if boundary.slow != 0 {
		t.Fatal("exactly 500000 B/s")
	}
	var c uploadCurve
	for i, n := range []int64{1, 400001, 900001, 1300001} {
		c.observe(start, start.Add(time.Duration(i)*time.Second), n, math.MaxInt64)
	}
	last := start.Add(3 * time.Second)
	m := c.metrics(start, last, 1300001, false)
	if m["slow_ms"] != 2000 || m["longest_slow_ms"] != 1000 {
		t.Fatal(m)
	}
	if _, ok := m["at_25_ms"]; ok {
		t.Fatal("overflow")
	}
	for _, length := range []int64{-1, 12_000_000} {
		c = uploadCurve{}
		c.observe(start, last, 11_999_999, length)
		m = c.metrics(start, last, 11_999_999, false)
		if _, ok := m["tail_kbps"]; ok {
			t.Fatal("incomplete tail")
		}
		if _, ok := m["at_90_ms"]; ok != (length > 0) {
			t.Fatal(m)
		}
	}
}

func TestRequestDiagWorkload(t *testing.T) {
	_, d := Begin(context.Background(), "identity", false, 0)
	wait := int64(0)
	d.report.Sends = 1
	d.report.Attempts = []Attempt{{accountID: 8, Connections: 1, Status: 200, WaitHeaderMS: &wait}}
	secret := "private-name"
	record := func(id int64) { d.Workload(id, secret, &secret, nil, &secret, secret, true, 128000, 512, 115200, -1) }
	d.AccountSlot(7, 4, 10)
	record(7)
	if d.report.Workload != nil {
		t.Fatal("mismatched owner")
	}
	d.report.Attempts[0].Connections = 2
	record(8)
	if d.report.Workload != nil {
		t.Fatal("transport retry")
	}
	d.report.Attempts[0].Connections = 1
	record(8)
	p := d.report.Workload
	if p == nil || p.Ratio != "ge90" || p.Creation != "unknown" || p.Input != "128-256k" || p.Output != "lt1k" {
		t.Fatal(p)
	}
	if p.UncachedTokens == nil || *p.UncachedTokens != 12800 || p.AccountActive != 0 {
		t.Fatal(p)
	}
	d.AccountSlot(8, 3, 10)
	for read, expected := range map[int]int{-1: -1, 0: 100, 100: 0, 101: -1} {
		d.Workload(8, secret, nil, nil, nil, "", true, 100, 2, read, 7)
		w := d.report.Workload
		if w.AccountActive != 3 || w.AccountLimit != 10 || (w.UncachedTokens == nil) != (expected < 0) ||
			(expected >= 0 && *w.UncachedTokens != expected) {
			t.Fatal(read, w)
		}
	}
	for _, v := range []any{d.report, d.report.Compact()} {
		b, err := json.Marshal(v)
		if err != nil || strings.Contains(string(b), secret) || !strings.Contains(string(b), "workload") {
			t.Fatal("unsafe or missing workload")
		}
	}
	if cacheRatio(100, 0) != "0" || cacheRatio(100, -1) != "unknown" || cacheRatio(100, 101) != "unknown" {
		t.Fatal("ratio")
	}
}
