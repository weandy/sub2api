package requestdiag

import (
	"fmt"
	"hash/maphash"
	"strconv"
	"sync"
	"time"
)

// Input item hashes never enter logs or Ops snapshots.
var observationSeed = maphash.MakeSeed()

type itemKey struct {
	hash uint64
	size int
}

type inputSample struct {
	items     []itemKey
	toolBytes int
	tools     uint64
}

func (s *inputSample) add(raw []byte) {
	if len(s.items) < 2049 {
		s.items = append(s.items, itemKey{maphash.Bytes(observationSeed, raw), len(raw)})
	}
}

// Count a matching serialized input item at most once per occurrence.
// Reordering is allowed. Formatting differences are counted as new data.
func repeatedBytes(previous, current []itemKey) int {
	counts := make(map[itemKey]int, len(previous))
	for _, item := range previous {
		counts[item]++
	}
	n := 0
	for _, item := range current {
		if counts[item] > 0 {
			counts[item]--
			n += item.size
		}
	}
	return n
}

type SessionObservation struct {
	ComparisonTag        string `json:"comparison_tag,omitempty"`
	PreviousWaitMS       *int64 `json:"previous_wait_ms,omitempty"`
	ResponseModelChanged *bool  `json:"response_model_changed,omitempty"`
	Tag                  string `json:"tag"`
	Bytes                int    `json:"bytes"`
	Delta                *int   `json:"delta,omitempty"`
	ToolBytes            *int   `json:"tool_bytes,omitempty"`
	ToolDelta            *int   `json:"tool_delta,omitempty"`
	RepeatedBytes        *int   `json:"repeated_bytes,omitempty"`
	Cache                *int   `json:"cache_bp,omitempty"`
	PreviousCache        *int   `json:"previous_cache_bp,omitempty"`
	AccountChanged       *bool  `json:"account_changed,omitempty"`
	ModelChanged         *bool  `json:"model_changed,omitempty"`
	RouteChanged         *bool  `json:"route_changed,omitempty"`
	ToolsChanged         *bool  `json:"tools_changed,omitempty"`
}

type sessionPoint struct {
	wait          *int64
	profile       executionProfile
	stream        bool
	responseModel uint64
	tag           string
	finished      time.Time
	size          int
	sample        *inputSample
	cache         *int
	account       int64
	model, route  uint64
}

// Fixed slots bound memory even with adversarial session IDs. A collision
// evicts the baseline, never joins different sessions. Tags rotate daily.
var recent [256]struct {
	sync.Mutex
	sessionPoint
}

// Scope the comparison more narrowly than the existing per-user shape tag.
func (d *Trace) ScopeKey(id int64) {
	if d != nil && d.session != "" {
		if id <= 0 {
			d.session = ""
			return
		}
		d.session = privateTag("key-session", d.session, strconv.FormatInt(id, 10))
	}
}

// Scope comparisons to the original endpoint without retaining a host or URL.
func (d *Trace) ScopeEndpoint(host, path string) {
	if d != nil && d.session != "" && host != "" && path != "" {
		d.endpoint = privateTag("endpoint", host, path)
	}
}

func (d *Trace) observeSession(account int64) {
	r := &d.report
	if d.session == "" || d.decoded <= 0 || r.Canceled || r.Quality.Disconnect != "" ||
		r.Workload == nil || !r.SingleSendMatches(account) {
		return
	}
	switch r.Quality.Terminal {
	case "completed", "done", "non_stream":
	default:
		return
	}
	cur := sessionPoint{wait: r.Attempts[0].WaitByteMS, profile: d.profile, stream: r.Workload.Stream,
		tag: d.session, responseModel: d.responseModel, size: d.decoded, sample: d.sample, cache: d.cache,
		account: account, model: d.model, route: r.Attempts[0].route}
	o := &SessionObservation{Tag: cur.tag, Bytes: cur.size, Cache: cur.cache}
	// Bind non-adjacent turns to the same private execution profile. The
	// snapshot also checks the audited user, account, CDN node and protocol.
	if d.endpoint != "" && cur.profile.verified && cur.model != 0 && cur.responseModel != 0 &&
		cur.route != 0 && cur.wait != nil && r.Workload.UncachedTokens != nil {
		o.ComparisonTag = privateTag("comparison-v1", cur.tag, d.endpoint,
			fmt.Sprint(cur.account, cur.model, cur.responseModel, cur.route, cur.profile, cur.stream))
	}
	r.Session = o
	if cur.sample != nil {
		o.ToolBytes = &cur.sample.toolBytes
	}
	slot := &recent[maphash.String(observationSeed, cur.tag)%uint64(len(recent))]
	slot.Lock()
	now := time.Now()
	cur.finished = now
	prev := slot.sessionPoint
	if prev.tag == cur.tag && prev.finished.After(d.start) {
		// Concurrent turns have ambiguous ordering. Invalidate the baseline.
		slot.sessionPoint = sessionPoint{}
		slot.Unlock()
		return
	}
	slot.sessionPoint = cur
	slot.Unlock()
	if prev.tag != cur.tag || now.Sub(prev.finished) > 30*time.Minute {
		return
	}
	o.Delta = new(cur.size - prev.size)
	o.AccountChanged = new(prev.account != cur.account)
	o.ModelChanged = new(prev.model != cur.model)
	if prev.responseModel != 0 && cur.responseModel != 0 {
		o.ResponseModelChanged = new(prev.responseModel != cur.responseModel)
	}
	o.RouteChanged = new(prev.route != cur.route)
	o.PreviousCache = prev.cache
	if cur.wait != nil && cur.profile.verified && cur.model != 0 && cur.route != 0 && cur.responseModel != 0 &&
		prev.account == cur.account && prev.model == cur.model && prev.route == cur.route &&
		prev.responseModel == cur.responseModel && prev.profile == cur.profile && prev.stream == cur.stream {
		o.PreviousWaitMS = prev.wait
	}
	if prev.sample != nil && cur.sample != nil {
		o.ToolsChanged = new(prev.sample.tools != cur.sample.tools)
		o.ToolDelta = new(cur.sample.toolBytes - prev.sample.toolBytes)
		o.RepeatedBytes = new(repeatedBytes(prev.sample.items, cur.sample.items))
	}
}
