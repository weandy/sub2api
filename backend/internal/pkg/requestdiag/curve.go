package requestdiag

import "time"

type UploadStall struct {
	OffsetMS   int64  `json:"offset_ms"`
	DurationMS int64  `json:"duration_ms"`
	AtBytes    int64  `json:"at_bytes"`
	BeforeKBps *int64 `json:"before_kBps,omitempty"`
	AfterKBps  *int64 `json:"after_kBps,omitempty"`
}

// Average between positive reads in a continuous run. Exclude the initial
// read of each run, as well as the adjacent stall and any final EOF wait.
func (r *Reader) closeSegment() *int64 {
	elapsed := r.lastData.Sub(r.start) - r.segment.elapsed
	if elapsed < time.Millisecond || r.progress.ReceivedBytes <= r.segment.bytes {
		return nil
	}
	speed := int64(float64(r.progress.ReceivedBytes-r.segment.bytes) / elapsed.Seconds() / 1000)
	if n := len(r.timeline); n > 0 && r.progress.Stalls1s == n {
		r.timeline[n-1].AfterKBps = &speed
	}
	return &speed
}

type uploadPoint struct {
	elapsed time.Duration
	bytes   int64
}

// Fixed state per reader. Never retain chunks or assume that bytes arrived
// uniformly during a blocked Read.
type uploadCurve struct {
	points                               [6]uploadPoint
	gaps                                 [5]int64
	window                               uploadPoint
	measured, slow, consecutive, longest time.Duration
}

func (c *uploadCurve) gap(d time.Duration) {
	switch {
	case d < 50*time.Millisecond:
		c.gaps[0]++
	case d < 100*time.Millisecond:
		c.gaps[1]++
	case d < 250*time.Millisecond:
		c.gaps[2]++
	case d < time.Second:
		c.gaps[3]++
	default:
		c.gaps[4]++
	}
}

func (c *uploadCurve) observe(start, now time.Time, received, length int64) {
	point := uploadPoint{now.Sub(start), received}
	for i, threshold := range [...]int64{256000, 512000} {
		if c.points[i].bytes == 0 && received >= threshold {
			c.points[i] = point
		}
	}
	if length > 0 {
		for i, percent := range [...]int64{25, 50, 75, 90} {
			if c.points[i+2].bytes != 0 {
				continue
			}
			// Round up, including for untrusted lengths close to MaxInt64.
			threshold := length/100*percent + (length%100*percent+99)/100
			if received >= threshold {
				c.points[i+2] = point
			}
		}
	}
	// Start after first data. Close a non-overlapping window at the first
	// positive read after one second. A final partial window stays unclassified.
	if c.window.bytes == 0 {
		c.window = point
		return
	}
	delta := point.elapsed - c.window.elapsed
	if delta < time.Second {
		return
	}
	c.measured += delta
	// 500,000 bytes/s = one byte per 2,000 ns. Round the required
	// byte count up without multiplying a potentially large byte count.
	if received-c.window.bytes <= (delta.Nanoseconds()-1)/2000 {
		c.slow += delta
		c.consecutive += delta
		c.longest = max(c.longest, c.consecutive)
	} else {
		c.consecutive = 0
	}
	c.window = point
}

func (c *uploadCurve) metrics(start, last time.Time, received int64, complete bool) map[string]int64 {
	out := map[string]int64{
		"measured_ms": c.measured.Milliseconds(), "slow_ms": c.slow.Milliseconds(), "longest_slow_ms": c.longest.Milliseconds(),
	}
	for i, name := range [...]string{"gap_lt50", "gap_50_100", "gap_100_250", "gap_250_1000", "gap_ge1000"} {
		out[name] = c.gaps[i]
	}
	for i, name := range [...]string{"at_256kb_ms", "at_512kb_ms", "at_25_ms", "at_50_ms", "at_75_ms", "at_90_ms"} {
		if c.points[i].bytes > 0 {
			out[name] = c.points[i].elapsed.Milliseconds()
		}
	}
	// Use observed byte counts at each crossing so a single large read
	// cannot invent a tail transfer or inflate the speed of the next segment.
	speed := func(name string, from, to uploadPoint) {
		d := to.elapsed - from.elapsed
		if d >= time.Millisecond && to.bytes > from.bytes {
			out[name] = int64(float64(to.bytes-from.bytes) / d.Seconds() / 1000)
		}
	}
	half, tail := c.points[3], c.points[5]
	if half.bytes > 0 {
		speed("first_half_kbps", uploadPoint{}, half)
		if complete {
			end := uploadPoint{last.Sub(start), received}
			speed("second_half_kbps", half, end)
			if tail.bytes > 0 {
				speed("tail_kbps", tail, end)
			}
		}
	}
	return out
}
