package requestdiag

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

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
