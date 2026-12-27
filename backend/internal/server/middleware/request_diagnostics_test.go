package middleware

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestdiag"
	"github.com/gin-gonic/gin"
)

func TestRequestDiagnosticsIngress(t *testing.T) {
	router := gin.New()
	router.Use(RequestLogger(), RequestDiagnostics(true, 1, ""), RequestBodyLimit(2<<20), RejectConflictingRequestFields())
	var trace *requestdiag.Trace
	router.POST("/v1/responses", func(c *gin.Context) {
		trace = requestdiag.From(c.Request.Context())
		body, err := httputil.ReadLenientJSONRequestBodyWithPrealloc(c.Request, 16<<20)
		if err != nil || len(body) < 10_000_000 || c.Request.Header.Get("Content-Encoding") != "" {
			t.Fatal("decoded request")
		}
		if p, ok := c.Request.Body.(*httputil.PrereadBody); !ok || &p.Bytes()[0] != &body[0] {
			t.Fatal("preread lost")
		}
		trace.ObserveShape(body, true)
		_, _ = c.Writer.WriteString("data: ok\n\n")
		c.Writer.Flush()
	})
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte(`{"input":"` + strings.Repeat("a", 10_317_000) + `"}`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/v1/responses", &buf)
	wireLength := req.ContentLength
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("X-Request-ID", "untrusted")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if trace == nil || !rec.Flushed || rec.Body.String() != "data: ok\n\n" || rec.Header().Get("X-Request-ID") == "untrusted" {
		t.Fatal("response changed")
	}
	r, keep := trace.Finish(200, false)
	if r.Progress == nil || !r.Progress.Complete || r.Progress.ReceivedBytes != wireLength ||
		r.Progress.CompletionRatio == nil || *r.Progress.CompletionRatio != 1 || r.LogRate != 1 {
		t.Fatalf("original wire progress: %+v", r.Progress)
	}
	if !keep || r.Encoding != "gzip" || r.Decoded != "10-20MB" || r.Wire == r.Decoded || r.ShapeStatus != "ok" {
		t.Fatalf("%+v", r)
	}
	for _, event := range []string{"first_data", "body_eof", "decoded", "first_write", "first_flush"} {
		if _, ok := r.Offsets[event]; !ok {
			t.Fatal(event)
		}
	}
	for _, stage := range []string{"body_read", "body_decode", "conflict_scan"} {
		if _, ok := r.Durations[stage]; !ok {
			t.Fatal(stage)
		}
	}
}

func TestRequestDiagnosticsScope(t *testing.T) {
	router := gin.New()
	router.Use(RequestDiagnostics(false, 0, ""))
	for _, path := range []string{"/v1/responses", "/responses", "/backend-api/codex/responses", "/v1/responses/compact", "/v1/chat/completions"} {
		router.Any(path, func(c *gin.Context) {
			if requestdiag.From(c.Request.Context()) != nil {
				c.Status(http.StatusAccepted)
			} else {
				c.Status(http.StatusOK)
			}
		})
		for _, method := range []string{"POST", "GET"} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
			if (rec.Code == http.StatusAccepted) != (method == "POST" && strings.HasSuffix(path, "/responses")) {
				t.Fatalf("%s %s", method, path)
			}
		}
	}
}

func TestInferenceUploadTiming(t *testing.T) {
	for _, tc := range []struct {
		route, path        string
		declared           int64
		measured, complete bool
	}{
		{"/v1/chat/completions", "/v1/chat/completions", 2, true, true},
		{"/v1/messages", "/v1/messages", -1, true, true},
		{"/v1beta/models/*modelAction", "/v1beta/models/demo:generateContent", 3, true, false},
		{"/v1/responses", "/v1/responses", 2, true, true},
		{"/unrelated", "/unrelated", 2, false, false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Next()
				u, ok := c.Value(uploadTimingKey).(uploadTiming)
				if ok != tc.measured || u.complete != tc.complete || (ok && u.bytes != 2) {
					t.Fatalf("measurement %+v, present %v", u, ok)
				}
			}, RequestDiagnostics(false, 0, "192.0.2.1"), RequestBodyLimit(1024), RejectConflictingRequestFields())
			router.POST(tc.route, func(c *gin.Context) {
				body, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
				if err != nil || string(body) != "{}" {
					t.Fatal("preread lost")
				}
			})
			req := httptest.NewRequest("POST", tc.path, strings.NewReader("{}"))
			req.ContentLength = tc.declared
			req.RemoteAddr = "192.0.2.1:9000"
			req.Header.Set(ingressHeader, strings.Repeat("a", 32))
			router.ServeHTTP(httptest.NewRecorder(), req)
		})
	}
	for _, u := range []uploadTiming{{bytes: 100, ms: 2}, {bytes: 100, complete: true}, {bytes: 100, ms: 2, complete: true}} {
		fields := u.fields()
		if u.complete && u.ms > 0 {
			if len(fields) != 4 || fields[3].Integer != 50000 {
				t.Fatalf("wrong throughput fields: %v", fields)
			}
		} else if len(fields) != 3 {
			t.Fatal("rate for incomplete or unmeasurable upload")
		}
	}
}

func TestRequestDiagTrustedIngress(t *testing.T) {
	id := strings.Repeat("f", 32)
	trusted := netip.MustParseAddr("192.0.2.1")
	for _, tc := range []struct {
		peer   string
		values []string
		want   string
	}{
		{"192.0.2.1:9000", []string{id}, id},
		{"192.0.2.2:9000", []string{id}, ""},
		{"192.0.2.1:9000", []string{id, id}, ""},
		{"192.0.2.1:9000", []string{"invalid"}, ""},
	} {
		req := httptest.NewRequest("POST", "/responses", nil)
		req.RemoteAddr = tc.peer
		req.Header.Set("X-Forwarded-For", trusted.String())
		for _, v := range tc.values {
			req.Header.Add(ingressHeader, v)
		}
		if got := takeIngressID(req, trusted); got != tc.want || req.Header.Get(ingressHeader) != "" {
			t.Fatalf("peer %s: %q", tc.peer, got)
		}
	}
}

func TestVisitorOnlyAffectsUsage(t *testing.T) {
	for _, tc := range []struct {
		peer, visitor string
		trusted       bool
	}{
		{"172.17.0.1:80", "8.8.8.8", true},
		{"172.17.0.1:80", "2001:4860:4860::8888", true},
		{"172.17.0.1:80", "10.0.0.1", false},
		{"172.17.0.1:80", "8.8.8.8,1.1.1.1", false},
		{"172.17.0.2:80", "8.8.8.8", false},
	} {
		router := gin.New()
		router.Use(RequestDiagnostics(false, 0, "172.17.0.1"))
		router.POST("/v1/responses", func(c *gin.Context) {
			if (!tc.trusted && ip.UsageClientIP(c) != "") || (ip.UsageClientIP(c) == tc.visitor) != tc.trusted || ip.GetClientIP(c) == tc.visitor || c.GetHeader("X-Sub2api-Visitor") != "" {
				t.Fatalf("unexpected visitor handling: %+v", tc)
			}
		})
		req := httptest.NewRequest("POST", "/v1/responses", nil)
		req.RemoteAddr = tc.peer
		req.Header.Set(ingressHeader, strings.Repeat("a", 32))
		req.Header.Set("X-Sub2api-Visitor", tc.visitor)
		req.Header.Set("CF-Connecting-IP", "9.9.9.9")
		router.ServeHTTP(httptest.NewRecorder(), req)
	}
}
