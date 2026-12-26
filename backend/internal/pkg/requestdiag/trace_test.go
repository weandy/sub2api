package requestdiag

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"
)

func TestRequestDiagSendOwnership(t *testing.T) {
	ctx, d := Begin(context.Background(), "identity", false, 0)
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://example.invalid", nil)
	_, finish := TraceHTTP(UpstreamForAccount(req, 782341))
	finish(nil)
	report, _ := d.Finish(200, false)
	if !report.SingleSendMatches(782341) || report.SingleSendMatches(782342) || report.SingleSendMatches(0) {
		t.Fatal("only the actual sending account can be attributed")
	}
	raw, err := json.Marshal(report)
	if err != nil || strings.Contains(string(raw), "782341") {
		t.Fatal("sender identity in diagnostic report")
	}
	report.Sends++
	if report.SingleSendMatches(782341) {
		t.Fatal("multi-send request attributed to a single account")
	}
}

func TestRequestDiagCategories(t *testing.T) {
	const tool = `{"name":"private_tool","parameters":{"type":"object"}}`
	const out = `{"output":[{"type":"input_image","image_url":"data:private"}],"type":"function_call_output"}`
	const content = `{"text":"a\\\"b\u0041","type":"input_text"}`
	body := []byte(`{"instructions":"private","input":[
 {"content":[` + content + `,{"type":"input_image","image_url":"data:image/jpeg;base64,xxx"},
 {"type":"input_image","image_url":"https://private"},
 {"file_data":"private","type":"input_file"}],"type":"message"},
 {"content":"system text","role":"developer"},
 {"type":"function_call","arguments":"{}"},` + out + `,
 {"type":"reasoning","encrypted_content":"private"},
 {"type":"unknown","private":"private"}],"to\u006fls":[` + tool + `],"private_key":0}`)
	if !json.Valid(body) {
		t.Fatal("fixture")
	}
	counts, status := scanShape(body, time.Now().Add(time.Second))
	if status != "ok" {
		t.Fatal(status)
	}
	sum := 0
	for i, c := range counts {
		if c.count == 0 || c.bytes == 0 {
			t.Errorf("missing %s", names[i])
		}
		sum += c.bytes
	}
	if sum != len(body) || counts[schema].bytes != len(tool) || counts[result].bytes != len(out) || counts[text].bytes != len(content) || counts[image].count != 1 || counts[instructions].count != 2 {
		t.Fatalf("non-exclusive spans: %+v", counts)
	}
	_, d := Begin(context.Background(), "identity", true, 0.25)
	d.draw = 0
	d.Decoded(len(body))
	d.ObserveShape(body, true)
	report, keep := d.Finish(200, false)
	data, err := json.Marshal(report)
	if err != nil || !keep || report.ShapeStatus != "ok" || strings.Contains(string(data), "private") {
		t.Fatal("anonymous report")
	}
}

func TestRequestDiagWhitespaceAndEscapes(t *testing.T) {
	body := []byte(`  {
		"input" : [ { "content" : [ { "text" : "a\\\"b", "ty\u0070e" : "input_text" } ],
		"role" : "developer" } , { "type" : "message", "content" : "abc" } ],
		"tools" : [ { "parameters" : [ true, false, 2, null ] } ],
		"other" : 3.14
	}  `)
	if !json.Valid(body) {
		t.Fatal("fixture")
	}
	counts, status := scanShape(body, time.Now().Add(time.Second))
	if status != "ok" || counts[instructions].count != 1 || counts[text].bytes != 5 || counts[schema].count != 1 || counts[other].count != 1 {
		t.Fatalf("%s: %+v", status, counts)
	}
}

func TestRequestDiagSamplingLimits(t *testing.T) {
	for size, want := range map[int]float64{1_000_000: 0.001, 1_000_001: 0.005, 5_000_000: 0.005, 5_000_001: 0.02, 10_000_000: 0.02, 10_000_001: 0.25, 10_317_000: 0.25, 23_000_000: 0.25} {
		if got := shapeRate(size, 0.25); got != want {
			t.Fatalf("size %d rate %v", size, got)
		}
	}
	body := []byte(`{"input":"` + strings.Repeat("a", 10_317_000) + `"}`)
	_, d := Begin(context.Background(), "identity", true, 0.25)
	d.draw = 0.24
	d.Decoded(len(body))
	d.ObserveShape(body, true)
	report, kept := d.Finish(200, false)
	if !kept || report.Shape["text"].Bytes != "10-20MB" || report.ShapeRate != 0.25 {
		t.Fatalf("%+v", report)
	}
	_, d = Begin(context.Background(), "identity", true, 0.25)
	d.Decoded(len(body))
	d.draw = 0.26
	d.ObserveShape(body, true)
	if r, kept := d.Finish(200, false); !kept || r.LogRate != 1 || r.Shape != nil {
		t.Fatal("large timing must survive an unsampled shape")
	}
	_, d = Begin(context.Background(), "identity", true, 0.25)
	d.Decoded(len(body))
	d.draw = 0
	scanSlot <- struct{}{}
	d.ObserveShape(body, true)
	<-scanSlot
	d.ObserveShape(body, true)
	if d.report.ShapeStatus != "busy" {
		t.Fatal("must skip busy scanner")
	}
	_, d = Begin(context.Background(), "identity", true, 1)
	d.Decoded(len(body))
	d.ObserveShape(body, false)
	if d.report.ShapeStatus != "changed" {
		t.Fatal("rewritten body")
	}
	if _, status := scanShape(body, time.Now().Add(-time.Second)); status != "timeout" {
		t.Fatal(status)
	}
	deep := []byte(`{"input":null,"extra":` + strings.Repeat("[", 65) + strings.Repeat("]", 65) + "}")
	if _, status := scanShape(deep, time.Now().Add(time.Second)); status != "depth" {
		t.Fatal(status)
	}
}

func TestRequestDiagLateAndRepeatedCallbacks(t *testing.T) {
	ctx, d := Begin(context.Background(), "identity", false, 0)
	req, err := http.NewRequestWithContext(ctx, "POST", "http://127.0.0.1/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, finish := TraceHTTP(req); finish != nil {
		t.Fatal("auxiliary HTTP call traced")
	}
	for i := 0; i < 5; i++ {
		tr, finish := TraceHTTP(Upstream(req))
		hooks := httptrace.ContextClientTrace(tr.Context())
		hooks.GetConn("ignored")
		hooks.GotConn(httptrace.GotConnInfo{Reused: true})
		if i == 1 {
			hooks.GotConn(httptrace.GotConnInfo{})
		}
		hooks.WroteRequest(httptrace.WroteRequestInfo{})
		hooks.GotFirstResponseByte()
		finish(&http.Response{StatusCode: 200, ProtoMajor: 2})
		hooks.GotConn(httptrace.GotConnInfo{})
	}
	r, keep := d.Finish(200, false)
	if !keep || r.Sends != 5 || len(r.Attempts) != 4 || r.Attempts[0].Connections != 1 || r.Attempts[0].WaitHeaderMS == nil || r.Attempts[1].WaitHeaderMS != nil ||
		r.Attempts[0].WaitByteMS == nil || r.Attempts[0].HeaderReadMS == nil || r.Attempts[1].WaitByteMS != nil {
		t.Fatalf("%+v", r)
	}
}

func TestRequestDiagFirstValidatedShape(t *testing.T) {
	_, d := Begin(context.Background(), "identity", true, 0.25)
	d.draw = 0
	body := []byte(`{"input":"original"}`)
	d.Decoded(len(body))
	d.ObserveShape(body, true)
	d.ObserveShape([]byte(`{"tools":["other"]} `), true)
	if _, ok := d.report.Shape["text"]; !ok || d.report.ShapeStatus != "ok" {
		t.Fatal("rewritten shape replaced original")
	}
}

func TestRequestDiagTimingSelection(t *testing.T) {
	for _, event := range []string{"first_write", "first_flush"} {
		_, slow := Begin(context.Background(), "identity", false, 0)
		slow.draw = 0.99
		slow.start = time.Now().Add(-9 * time.Second)
		slow.Mark(event)
		if _, keep := slow.Finish(200, false); !keep {
			t.Fatal(event)
		}
	}
	_, d := Begin(context.Background(), "identity", false, 1)
	d.draw = 0.99
	d.start = time.Now().Add(-time.Minute)
	d.Decoded(10_000_000)
	d.ObserveShape(nil, false)
	r, keep := d.Finish(200, false)
	if keep || r.LogRate != 0.10 || r.ShapeStatus != "" {
		t.Fatal("long stream alone should not trigger retention or shape sampling")
	}
	d.Add("scheduler", time.Now().Add(-9*time.Second))
	if _, keep = d.Finish(200, false); !keep {
		t.Fatal("slow scheduler")
	}
	_, d = Begin(context.Background(), "identity", false, 0)
	d.draw = 0.99
	for _, status := range []int{408, 499, 500, 503} {
		if _, keep = d.Finish(status, false); !keep {
			t.Fatal(status)
		}
	}
	if _, keep = d.Finish(200, true); !keep {
		t.Fatal("client cancellation")
	}
}

func TestUploadProgressAndTerminalWait(t *testing.T) {
	_, d := Begin(context.Background(), "identity", false, 0)
	d.DeclareLength(25_000_000)
	d.draw = .999
	start := time.Now().Add(-time.Minute)
	d.start = start
	r := Reader{Trace: d, start: start}
	r.observe(1_000_000, start.Add(2*time.Second))
	r.observe(10_000_000, start.Add(3*time.Second))
	r.observe(4_000_000, start.Add(8*time.Second))
	r.observe(5_000_000, start.Add(18*time.Second))
	r.end = start.Add(31 * time.Second)
	r.Finish()
	report, keep := d.Finish(400, false)
	p := report.Progress
	if !keep || p.Complete || p.ReceivedBytes != 20_000_000 || *p.CompletionRatio != 0.8 ||
		p.MaxGapMS != 10000 || p.Stalls1s != 3 || p.Stalls5s != 2 || p.Stalls10s != 1 || p.TailWaitMS != 13000 {
		t.Fatalf("partial progress: %+v", p)
	}
	for i, ms := range []int64{2000, 3000, 3000, 8000, 18000} {
		if report.Durations[milestones[i].name] != ms {
			t.Fatal(report.Durations)
		}
	}
}

func TestUploadTimingRetention(t *testing.T) {
	for _, tc := range []struct {
		declared int64
		received int
		rate     float64
		complete bool
	}{
		{-1, 5_000_000, .01, true},
		{5_000_001, 5_000_001, .10, true},
		{10_000_000, 10_000_000, .10, true},
		{-1, 10_000_001, 1, true},
		{10_000_001, 0, 1, false},
		{100, 20, 1, false},
	} {
		_, d := Begin(context.Background(), "identity", false, 0)
		d.draw = .999
		d.DeclareLength(tc.declared)
		r := Reader{Trace: d, Source: strings.NewReader("")}
		r.progress.ReceivedBytes = int64(tc.received)
		if _, err := r.Read(make([]byte, 1)); err != io.EOF {
			t.Fatal(err)
		}
		r.Finish()
		report, keep := d.Finish(200, false)
		if report.LogRate != tc.rate || keep != (tc.rate == 1) || report.Progress.Complete != tc.complete ||
			(report.Progress.CompletionRatio != nil) != (tc.declared > 0) {
			t.Fatalf("case %+v report %+v", tc, report)
		}
	}
	_, d := Begin(context.Background(), "identity", false, 0)
	d.draw = .999
	d.BodyFailed("truncated_body")
	if _, keep := d.Finish(400, false); !keep {
		t.Fatal("short read failure dropped")
	}
}

func TestRequestDiagEarlyResponse(t *testing.T) {
	ctx, d := Begin(context.Background(), "identity", false, 0)
	req, err := http.NewRequestWithContext(ctx, "POST", "http://127.0.0.1/", strings.NewReader("synthetic"))
	if err != nil {
		t.Fatal(err)
	}
	tr, finish := TraceHTTP(Upstream(req))
	hooks := httptrace.ContextClientTrace(tr.Context())
	hooks.GotConn(httptrace.GotConnInfo{})
	hooks.GotFirstResponseByte()
	finish(&http.Response{StatusCode: 413})
	hooks.WroteRequest(httptrace.WroteRequestInfo{})
	r, _ := d.Finish(413, false)
	a := r.Attempts[0]
	if !a.EarlyResponse || a.WaitHeaderMS != nil || a.WriteMS != nil || a.RequestSize != "0-1KB" {
		t.Fatalf("early response: %+v", a)
	}
}

func BenchmarkShapeLarge(b *testing.B) {
	for _, fixture := range []struct{ name, body string }{
		{"inline", `{"input":[{"type":"input_image","image_url":"data:` + strings.Repeat("a", 10_317_000) + `"}]}`},
		{"tools", `{"input":[` + strings.Repeat(`{"type":"function_call_output","output":"some escaped \"text\" and a result"},`, 140000) + `"end"]}`},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			body := []byte(fixture.body)
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				if _, status := scanShape(body, time.Now().Add(time.Second)); status != "ok" {
					b.Fatal(status)
				}
			}
		})
	}
}
