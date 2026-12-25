package requestdiag

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFailureShapePrivacyAndPairing(t *testing.T) {
	body := []byte(`{"previous_response_id":"private-prev","tools":[{"name":"private-tool"}],"input":[
        {"type":"function_call_output","call_id":"private-a","output":"private-output"},
        {"type":"function_call","call_id":"private-a","arguments":"private-args"},
        {"type":"custom_tool_call_output","call_id":"private-b"},
        {"type":"item_reference","id":"private-b"},
        {"type":"mcp_tool_call_output","call_id":"private-c"},
        {"type":"tool_search_output","call_id":"private-c"},
        {"type":"function_call_output","name":"private-standalone"},
        {"type":"reasoning","encrypted_content":"private-sealed"},
        {"type":"compaction"}
    ]}`)
	_, d := Begin(context.Background(), "identity", true, 1)
	d.draw = 0.99
	d.Decoded(len(body))
	d.ObserveShape(body, true)
	d.ObserveShape(body, true) // Composite routing and handler observe the same original.
	if d.report.Structure != nil {
		t.Fatal("unsampled")
	}
	status, a := d.FailureShape(body, true)
	if status != "ok" || a == nil || a.InputItems != 9 || a.Calls != 1 || a.Outputs != 5 || a.Unmatched != 2 || a.Duplicates != 1 || a.Tools != 1 || a.Encrypted != 1 || a.Reasoning != 1 || !a.HasPreviousResponseID || !a.HasCompaction {
		t.Fatalf("%s %+v", status, a)
	}
	d.TagSession(1, 2, "private-session")
	first := a.SessionTag
	d.TagSession(1, 3, "private-session")
	if first == "" || a.SessionTag == first {
		t.Fatal("session tags must be user scoped")
	}
	report, keep := d.Finish(200, false)
	raw, err := json.Marshal(report)
	if !keep || err != nil || strings.Contains(string(raw), "private") || report.ShapeTrigger != "failure" || report.ShapeRate != 1 {
		t.Fatal(string(raw))
	}
}

func TestFailureShapeRewrite(t *testing.T) {
	body := []byte(`{"input":"test"}`)
	_, d := Begin(context.Background(), "identity", true, 1)
	d.draw = 0.99
	d.Decoded(len(body))
	d.ObserveShape(body, true)
	d.MarkShapeRewrite()
	if status, summary := d.FailureShape(body, true); status != "changed" || summary != nil {
		t.Fatal(status, summary)
	}
}

func TestFailureShapeCoverage(t *testing.T) {
	for _, tt := range []struct {
		enabled, original bool
		status            string
	}{
		{false, true, "disabled"}, {true, false, "changed"}, {true, true, "id_limit"},
	} {
		body := []byte(`{"input":[{"type":"function_call_output","call_id":"` + strings.Repeat("x", 150) + `"}]}`)
		_, d := Begin(context.Background(), "identity", tt.enabled, 1)
		d.draw = 0.99
		d.Decoded(len(body))
		d.ObserveShape(body, true)
		status, value := d.FailureShape(body, tt.original)
		if status != tt.status || value != nil {
			t.Fatal(status, value)
		}
	}
}
