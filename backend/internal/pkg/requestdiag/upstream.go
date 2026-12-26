package requestdiag

import (
	"context"
	"hash/maphash"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

type upstreamKey struct{}

// Upstream scopes tracing to model sends. Other HTTP calls (for example a
// moderation request) may inherit the same request context.
func Upstream(req *http.Request) *http.Request {
	return UpstreamForAccount(req, 0)
}

// The account ID stays in process. Only a successful equality check reaches logs.
func UpstreamForAccount(req *http.Request, accountID int64) *http.Request {
	if From(req.Context()) == nil {
		return req
	}
	return req.WithContext(context.WithValue(req.Context(), upstreamKey{}, accountID))
}

type Attempt struct {
	route         uint64
	accountID     int64
	StartMS       int64  `json:"start_ms"`
	ElapsedMS     int64  `json:"elapsed_ms"`
	Status        int    `json:"status,omitempty"`
	HTTP          int    `json:"http_major,omitempty"`
	RequestSize   string `json:"request_size,omitempty"`
	Connections   int    `json:"connections"`
	Reused        bool   `json:"reused"`
	ConnectMS     *int64 `json:"connect_ms,omitempty"`
	WriteMS       *int64 `json:"write_ms,omitempty"`
	WaitHeaderMS  *int64 `json:"wait_header_ms,omitempty"`
	WaitByteMS    *int64 `json:"wait_byte_ms,omitempty"`
	HeaderReadMS  *int64 `json:"header_read_ms,omitempty"`
	FirstByteMS   *int64 `json:"first_byte_ms,omitempty"`
	EarlyResponse bool   `json:"early_response,omitempty"`
	WriteError    bool   `json:"write_error,omitempty"`
}

func (r Report) SingleSendMatches(accountID int64) bool {
	return accountID > 0 && r.Sends == 1 && len(r.Attempts) == 1 && r.Attempts[0].accountID == accountID
}

func interval(start, end time.Time) *int64 {
	if start.IsZero() || end.Before(start) {
		return nil
	}
	ms := end.Sub(start).Milliseconds()
	return &ms
}

// TraceHTTP surrounds Client.Do, before response decoding or body reads.
// A retry inside the transport can fire multiple callbacks. In that case
// suppress phase differences that would span separate writes.
func TraceHTTP(req *http.Request) (*http.Request, func(*http.Response)) {
	ctx := req.Context()
	accountID, traced := ctx.Value(upstreamKey{}).(int64)
	if !traced {
		return req, nil
	}
	d := From(ctx)
	start := time.Now()
	var mu sync.Mutex
	var get, got, wrote, first time.Time
	var writes int
	a := Attempt{accountID: accountID, StartMS: start.Sub(d.start).Milliseconds()}
	if req.URL != nil {
		a.route = maphash.String(observationSeed, req.URL.Scheme+"://"+req.URL.Host+req.URL.EscapedPath())
	}
	if req.ContentLength > 0 {
		a.RequestSize = sizeBucket(int(min(req.ContentLength, 20_000_001)))
	}
	hooks := &httptrace.ClientTrace{
		GetConn: func(string) {
			mu.Lock()
			get = time.Now()
			mu.Unlock()
		},
		GotConn: func(info httptrace.GotConnInfo) {
			mu.Lock()
			got = time.Now()
			a.Connections++
			a.Reused = info.Reused
			mu.Unlock()
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			mu.Lock()
			writes++
			if info.Err == nil {
				wrote = time.Now()
			} else {
				a.WriteError = true
			}
			mu.Unlock()
		},
		GotFirstResponseByte: func() {
			mu.Lock()
			if first.IsZero() {
				first = time.Now()
			}
			mu.Unlock()
		},
	}
	finish := func(resp *http.Response) {
		end := time.Now()
		mu.Lock()
		defer mu.Unlock()
		a.ElapsedMS = end.Sub(start).Milliseconds()
		a.FirstByteMS = interval(start, first)
		if resp != nil {
			a.Status = resp.StatusCode
			a.HTTP = resp.ProtoMajor
		}
		if a.Connections == 1 && writes <= 1 {
			a.ConnectMS = interval(get, got)
			a.WriteMS = interval(got, wrote)
			if resp != nil {
				a.EarlyResponse = wrote.IsZero() || end.Before(wrote) || (!first.IsZero() && first.Before(wrote))
				if !a.EarlyResponse {
					a.WaitHeaderMS = interval(wrote, end)
					// The first byte may belong to an informational response.
					if !first.IsZero() && !first.After(end) {
						a.WaitByteMS = interval(wrote, first)
						a.HeaderReadMS = interval(first, end)
					}
				}
			}
		}
		d.mu.Lock()
		d.report.Sends++
		if len(d.report.Attempts) < 4 {
			d.report.Attempts = append(d.report.Attempts, a)
		}
		d.mu.Unlock()
	}
	return req.WithContext(httptrace.WithClientTrace(ctx, hooks)), finish
}
