package candy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testSettings() SimSettings {
	return SimSettings{Settings: Defaults(), Fixture: "api-a", Group: "main", Model: "astra", Protocol: "responses", Scenario: "fail", Timeout: 90, Output: 4096, Limit: 50000}
}

func TestCandySyntheticRoute(t *testing.T) {
	for _, tc := range []struct{ fixture, protocol, model string }{
		{"oauth", "responses", "oauth-main-astra"}, {"api-a", "responses", "api-a-main-astra"}, {"api-b", "chat", "main-astra"},
	} {
		d := Dispatch{ID: 42, Settings: testSettings()}
		d.Settings.Fixture, d.Settings.Protocol = tc.fixture, tc.protocol
		raw, err := d.request()
		require.NoError(t, err)
		var body map[string]any
		require.NoError(t, json.Unmarshal(raw, &body))
		require.Len(t, body, 6)
		require.Equal(t, tc.model, body["model"])
		require.Equal(t, false, body["store"])
		require.Equal(t, true, body["stream"])
		if tc.protocol == "chat" {
			require.Equal(t, []any{map[string]any{"role": "user", "content": Prompt}}, body["messages"])
			require.Equal(t, "high", body["reasoning_effort"])
			require.Equal(t, float64(4096), body["max_completion_tokens"])
		} else {
			require.Equal(t, Prompt, body["input"])
			require.Equal(t, map[string]any{"effort": "high"}, body["reasoning"])
			require.Equal(t, float64(4096), body["max_output_tokens"])
		}
		for scenario, want := range map[string]string{"pass": "correct", "fail": "wrong", "interrupted": "availability", "mismatch": "unknown", "refusal": "unknown", "ambiguous": "unknown", "redirect": "availability", "rate_limit": "availability", "auth": "availability", "timeout": "availability"} {
			d.Settings.Scenario = scenario
			require.Equal(t, want, d.execute(context.Background()).Verdict, scenario)
		}
		for _, bad := range []string{"shadow", "expired", "plugin", "mapping_error", "capacity"} {
			d.Settings.Scenario = bad
			_, err = d.request()
			require.ErrorIs(t, err, ErrInvalid)
		}
	}
}

func TestCandySimCadence(t *testing.T) {
	cfg := testSettings()
	at := time.Date(2026, 12, 24, 10, 59, 59, 0, beijing)
	require.True(t, cfg.nextSlot(at, at).Equal(at.Add(time.Hour)))
	require.True(t, cfg.nextSlot(at, at.Add(182*time.Minute)).Equal(at.Add(4*time.Hour)))
	cfg.Offset = cfg.IntervalMinutes
	_, err := cfg.Preview()
	require.ErrorIs(t, err, ErrInvalid)
}

func TestCandyProbeClock(t *testing.T) {
	start := time.Now().UTC()
	wrong := ProbeResult{Verdict: "wrong"}
	p := Plan{Settings: testSettings()}
	require.Equal(t, "open", p.advance("routine", start, start, &wrong))
	early := p
	r := wrong
	require.Equal(t, "closed", early.advance("confirmation", start.Add(29*time.Second), start.Add(31*time.Second), &r))
	require.Equal(t, "timing", r.Reason)
	require.Equal(t, "open", p.advance("confirmation", *p.State.Next, *p.State.Next, &wrong))
	pass := ProbeResult{Verdict: "correct"}
	p.advance("diagnostic", start, start, &pass)
	require.Equal(t, 2, p.State.Wrong)
	for _, reason := range []string{"timeout", "budget", "interrupted", "replay"} {
		q := p
		invalid := ProbeResult{Verdict: "unknown", Reason: reason}
		require.Equal(t, "closed", q.advance("confirmation", *q.State.Next, *q.State.Next, &invalid))
		require.Zero(t, q.State.Wrong)
	}
	late := p
	r = wrong
	require.Equal(t, "closed", late.advance("confirmation", *late.State.Next, late.State.Deadline.Add(time.Microsecond), &r))
	require.Equal(t, "confirmed", p.advance("confirmation", *p.State.Next, *p.State.Deadline, &wrong))
	require.Equal(t, "", p.advance("routine", start, start, &wrong))
	require.Equal(t, 3, p.State.Wrong)
	require.Equal(t, "passed", p.advance("routine", start, start, &pass))
	require.Zero(t, p.State.Wrong)
}

func TestCandyProbeStream(t *testing.T) {
	frame := func(s string) string { return "data: " + s + "\n\n" }
	delta := frame(`{"type":"response.output_text.delta","sequence_number":0,"response_id":"r1","item_id":"m1","output_index":0,"content_index":0,"delta":"21"}`)
	end := frame(`{"type":"response.completed","sequence_number":1,"response":{"model":"m","id":"r1","status":"completed","output":[{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"21"}]}]}}`)
	choice := `{"index":0,"delta":{"content":"29","reasoning_content":"21"},"finish_reason":"stop"}`
	chat := func(c string) string { return frame(`{"id":"r2","model":"m","choices":[` + c + `]}`) }
	done := frame("[DONE]")
	for _, tc := range []struct{ name, protocol, data, verdict, reason string }{
		{"dedup", "responses", delta + delta + end, "correct", "integer"},
		{"partial", "responses", delta, "availability", "interrupted"},
		{"conflict", "responses", delta + strings.Replace(end, `"21"`, `"29"`, 1), "unknown", "conflict"},
		{"refusal", "responses", delta + strings.Replace(end, `"output_text"`, `"refusal"`, 1), "unknown", "refusal"},
		{"reasoning", "chat", chat(choice) + done, "wrong", "integer"},
		{"choices", "chat", chat(choice+","+choice) + done, "unknown", "conflict"},
		{"no_done", "chat", chat(choice), "availability", "interrupted"},
		{"trailing", "chat", chat(choice) + done + chat(choice), "unknown", "conflict"},
		{"oversize", "chat", chat(strings.Replace(choice, "29", strings.Repeat("2", 513), 1)) + done, "unknown", "oversize"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseProbeStream(tc.protocol, "m", []byte(tc.data))
			require.Equal(t, tc.verdict, got.Verdict)
			require.Equal(t, tc.reason, got.Reason)
		})
	}
}
