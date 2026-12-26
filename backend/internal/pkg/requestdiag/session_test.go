package requestdiag

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestSessionObservationContinuous(t *testing.T) {
	body := []byte(`{"input":[{"type":"function_call_output","output":"private"}]}`)
	response := "model"
	endpoint := "private-host"
	turn := func(ms int64, effort string, original bool) *SessionObservation {
		_, d := Begin(context.Background(), "identity", true, .5)
		d.draw = .99
		d.Decoded(len(body))
		d.ObserveShape(body, original)
		d.ObserveSessionInput(body, original)
		if d.report.Shape != nil || d.report.Structure != nil {
			t.Fatal("unexpected shape")
		}
		d.TagSession(1, 42, t.Name())
		d.ScopeKey(1)
		d.ScopeEndpoint(endpoint, "/responses")
		d.report.Sends = 1
		d.report.Attempts = []Attempt{{accountID: 9, route: 1, Status: 200, Connections: 1, WaitHeaderMS: &ms, WaitByteMS: &ms}}
		d.report.Quality.Terminal = "completed"
		d.Workload(9, "test", &effort, &effort, nil, "default", true, 100, 10, 20, 0, response)
		report, _ := d.FinishForAccount(200, false, 9)
		return report.Session
	}
	first := turn(0, "high", true)
	s := turn(1500, "high", true)
	if s.PreviousWaitMS == nil || *s.PreviousWaitMS != 0 || s.RepeatedBytes == nil || *s.RepeatedBytes != *s.ToolBytes || *s.ToolBytes == 0 {
		t.Fatalf("%+v", s)
	}
	if len(s.ComparisonTag) != 24 || s.ComparisonTag != first.ComparisonTag {
		t.Fatal("missing stable comparison tag")
	}
	endpoint = "other-host"
	if turn(50, "high", true).ComparisonTag == first.ComparisonTag {
		t.Fatal("cross-endpoint match")
	}
	endpoint = "private-host"
	s = turn(50, "low", false)
	if s.ComparisonTag == first.ComparisonTag || turn(50, "unverified", false).ComparisonTag != "" {
		t.Fatal("invalid execution match")
	}
	if s.PreviousWaitMS != nil || s.RepeatedBytes != nil {
		t.Fatal("changed effort or rewritten body")
	}
	turn(50, "custom-1", true)
	if turn(51, "custom-2", true).PreviousWaitMS != nil {
		t.Fatal("different values in other bucket")
	}
	response = ""
	turn(10, "low", true)
	if turn(11, "low", true).PreviousWaitMS != nil {
		t.Fatal("unknown response models")
	}
	_, disabled := Begin(context.Background(), "identity", true, 0)
	disabled.Decoded(10000001)
	large := []byte(`{"input":"` + strings.Repeat("a", 10000001-12) + `"}`)
	disabled.ObserveShape(large, true)
	disabled.ObserveSessionInput(large, true)
	if disabled.report.ShapeStatus != "unsampled" || disabled.sample != nil {
		t.Fatal("disabled large sampling")
	}
}

func TestSessionObservation(t *testing.T) {
	turn := func(user, account int64, body string, read int, sampled bool) Report {
		_, d := Begin(context.Background(), "identity", true, 1)
		if sampled {
			d.draw = 0
		} else {
			d.draw = .99
		}
		d.Decoded(len(body))
		d.ObserveShape([]byte(body), true)
		d.TagSession(1, user, "private-session")
		d.ScopeKey(7)
		d.report.Sends = 1
		d.report.Attempts = []Attempt{{accountID: account, Status: 200, Connections: 1, WaitHeaderMS: new(int64)}}
		d.report.Quality.Terminal = "completed"
		d.Workload(account, "private-model", nil, nil, nil, "", true, 100, 1, read, 0, "private-response")
		r, _ := d.FinishForAccount(200, false, account)
		return r
	}
	item := `{"type":"function_call_output","output":"private-text"}`
	first := `{"tools":[{"name":"private-tool"}],"input":[` + item + `]}`
	next := `{"tools":[],"input":[` + item + "," + item + `]}`
	if turn(2, 1, first, 98, true).Session.Delta != nil {
		t.Fatal("unexpected baseline")
	}
	r := turn(2, 3, next, 5, true)
	if r.Workload.InputTokens == nil || *r.Workload.InputTokens != 100 {
		t.Fatal("missing input")
	}
	s := r.Session
	if s.ResponseModelChanged == nil || *s.ResponseModelChanged || *s.RepeatedBytes != len(item) || *s.ToolDelta != len(item) || !*s.ToolsChanged || !*s.AccountChanged ||
		*s.Cache != 500 || *s.PreviousCache != 9800 || *s.Delta != len(next)-len(first) {
		t.Fatalf("%+v", s)
	}
	if raw, _ := json.Marshal(r.Compact()); strings.Contains(string(raw), "private") {
		t.Fatal("raw value")
	}
	if turn(2, 3, next, -1, false).Session.ToolDelta != nil {
		t.Fatal("unobserved shape")
	}
	if turn(2, 3, next, 99, true).Session.PreviousCache != nil {
		t.Fatal("unknown cache")
	}
	if turn(3, 3, next, 99, true).Session.Delta != nil {
		t.Fatal("cross-user join")
	}
}
