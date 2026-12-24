package candy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

type Simulator struct {
	db *sql.DB
}

type Policy struct {
	Budget
	Enabled      bool `json:"enabled"`
	Auto         bool `json:"auto"`
	Manual       bool `json:"manual"`
	Concurrency  int  `json:"concurrency"`
	PendingHours int  `json:"pending_hours"`
}
type SimPolicy struct {
	Currency string `json:"currency,omitempty"`
	Policy
	Epoch  int64  `json:"epoch"`
	Frozen string `json:"frozen"`
}
type SimSettings struct {
	Settings
	Fixture  string `json:"fixture"`
	Group    string `json:"group"`
	Model    string `json:"model"`
	Protocol string `json:"protocol"`
	Scenario string `json:"scenario"`
	Offset   int    `json:"offset"`
	Timeout  int    `json:"timeout"`
	Output   int    `json:"output"`
	Limit    int64  `json:"limit"`
}
type SimState struct {
	State
	Event    int64      `json:"event"`
	Cooldown *time.Time `json:"cooldown,omitempty"`
	Regular  *time.Time `json:"regular,omitempty"`
}
type Plan struct {
	ID       int64       `json:"id"`
	Revision int64       `json:"revision"`
	Settings SimSettings `json:"settings"`
	Evidence string      `json:"evidence"`
	State    SimState    `json:"state"`
	Next     *time.Time  `json:"next_at"`
	Blocked  string      `json:"blocked"`
	Archived bool        `json:"archived"`
}
type EditPlan struct {
	ID       int64       `json:"id"`
	Revision int64       `json:"revision"`
	Settings SimSettings `json:"settings"`
	Archive  bool        `json:"archive"`
}
type Preview struct {
	Mapped   string `json:"mapped"`
	Binding  string `json:"binding"`
	Version  string `json:"version"`
	Evidence string `json:"evidence"`
	Reserve  int64  `json:"reserve"`
	Blocked  string `json:"blocked"`
}

var scenarios = []string{"pass", "fail", "recover", "ambiguous", "timeout", "rate_limit", "auth", "interrupted", "refusal", "replay", "redirect", "http_error", "mismatch", "expired", "mapping_error", "shadow", "plugin", "capacity", "overrun", "late_bill", "free"}

func hash(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }

func (s SimSettings) Preview() (Preview, error) {
	if !s.Valid() || !slices.Contains(scenarios, s.Scenario) || !slices.Contains([]string{"api-a", "api-b", "oauth"}, s.Fixture) ||
		!slices.Contains([]string{"main", "backup"}, s.Group) || !slices.Contains([]string{"astra", "luna", "terra"}, s.Model) ||
		(s.Protocol != "responses" && s.Protocol != "chat") || s.Offset < 0 || s.Offset >= s.IntervalMinutes ||
		s.Timeout < 1 || s.Timeout > 180 || s.Output < 128 || s.Output > 4096 || s.Limit < 1 || s.Limit > 10000000 {
		return Preview{}, ErrInvalid
	}
	// Fixed synthetic price card. One simulation unit costs 10 micro-yuan.
	p := Preview{Version: Version + "/sim-v1", Mapped: s.Group + "-" + s.Model, Binding: "local/" + s.Fixture, Reserve: 9040 + int64(s.Output)*10}
	if s.Fixture != "api-b" {
		p.Mapped = s.Fixture + "-" + p.Mapped
	}
	switch {
	case s.Fixture == "oauth" && s.Protocol != "responses":
		p.Blocked = "unsupported"
	case slices.Contains([]string{"expired", "mapping_error", "shadow", "plugin", "capacity"}, s.Scenario):
		p.Blocked = s.Scenario
	case s.Limit < p.Reserve:
		p.Blocked = "limit"
	}
	// Scheduling edits do not change the request evidence, but do reset its revision.
	p.Evidence = hash(fmt.Sprintf("%s|%s|%s|%s|%s|%s|%d|%s", p.Version, Prompt, p.Binding, p.Mapped, s.Protocol, s.Effort, s.Output, s.Scenario))
	return p, nil
}

func (s Settings) nextSlot(origin, now time.Time) time.Time {
	if origin.After(now) {
		return origin
	}
	interval := time.Duration(s.IntervalMinutes) * time.Minute
	return origin.Add((now.Sub(origin)/interval + 1) * interval).UTC()
}

var beijing = time.FixedZone("CST", 8*3600)

type ProbeResult struct {
	Usage                               *ProbeUsage
	Verdict, Answer, Reason, ResponseID string
	RetrySeconds                        int
}

// advance uses dispatch time for spacing and completion time for the deadline.
// The event remains attached after confirmation until a regular pass.
func (p *Plan) advance(purpose string, sent, at time.Time, r *ProbeResult) (status string) {
	return p.State.advance(p.Settings.Settings, purpose, sent, at, r)
}

func (s *SimState) advance(cfg Settings, purpose string, sent, at time.Time, r *ProbeResult) (status string) {
	if r.Verdict == "availability" {
		until := at.Add(max(time.Duration(cfg.CooldownMinutes)*time.Minute, time.Duration(r.RetrySeconds)*time.Second))
		s.Cooldown = &until
	}
	if purpose == "diagnostic" {
		return ""
	}
	s.Last = &at
	if s.Deadline != nil && r.Verdict != "skipped" && r.Reason != "dispatch_uncertain" && (at.After(*s.Deadline) || sent.Before(*s.Next)) {
		*r = ProbeResult{Verdict: "unknown", Reason: "timing"}
	}
	s.Next = nil
	switch {
	case r.Verdict == "correct":
		s.Passed = &at
		status = "passed"
	case s.Wrong == 3:
		return ""
	case r.Verdict == "wrong":
		s.Wrong++
		delay := cfg.SecondSeconds
		if s.Wrong == 1 {
			deadline := at.Add(time.Duration(cfg.WindowMinutes) * time.Minute)
			s.First, s.Deadline = &at, &deadline
			delay = cfg.FirstSeconds
		}
		if s.Wrong == 3 {
			s.Deadline = nil
			return "confirmed"
		}
		next := at.Add(time.Duration(delay) * time.Second)
		if next.Before(*s.Deadline) {
			s.Next = &next
			return "open"
		}
		status = "closed"
	default:
		status = "closed"
	}
	s.Wrong, s.Deadline, s.First = 0, nil, nil
	return status
}

type Dispatch struct {
	ID            int64
	Settings      SimSettings
	Purpose       string
	Step          int
	Sent, Expires time.Time
	Confirmed     bool
}

func (d Dispatch) request() ([]byte, error) {
	p, err := d.Settings.Preview()
	if err != nil || p.Blocked != "" {
		return nil, ErrInvalid
	}
	body := map[string]any{"model": p.Mapped, "stream": true, "store": false}
	if d.Settings.Protocol == "chat" {
		body["messages"] = []map[string]string{{"role": "user", "content": Prompt}}
		body["reasoning_effort"] = d.Settings.Effort
		body["max_completion_tokens"] = d.Settings.Output
	} else {
		body["input"] = Prompt
		body["reasoning"] = map[string]string{"effort": d.Settings.Effort}
		body["max_output_tokens"] = d.Settings.Output
	}
	return json.Marshal(body)
}

// The transport has no network client, credentials, endpoints or retry path.
func (d Dispatch) execute(ctx context.Context) ProbeResult {
	body, err := d.request()
	if err != nil {
		return ProbeResult{Verdict: "unknown", Reason: "mismatch"}
	}
	p, _ := d.Settings.Preview()
	if ctx.Err() != nil {
		return ProbeResult{Verdict: "availability", Reason: "timeout"}
	}
	return fakeUpstream(d, body, p.Mapped)
}

func fakeUpstream(d Dispatch, body []byte, model string) ProbeResult {
	var input struct{ Model string }
	if json.Unmarshal(body, &input) != nil || input.Model != model {
		return ProbeResult{Verdict: "unknown", Reason: "mismatch"}
	}
	scenario := d.Settings.Scenario
	id := fmt.Sprintf("sim-%d", d.ID)
	answer := "21"
	switch scenario {
	case "fail":
		answer = "29"
	case "recover":
		if !d.Confirmed {
			answer = "29"
		}
	case "ambiguous":
		answer = "21 or 29"
	case "timeout", "auth", "http_error", "redirect":
		return ProbeResult{Verdict: "availability", Reason: scenario}
	case "rate_limit":
		return ProbeResult{Verdict: "availability", Reason: scenario, RetrySeconds: 1200}
	case "replay":
		id = "sim-duplicate"
		answer = "29"
	case "mismatch":
		model = "other"
	case "refusal":
		return ProbeResult{Verdict: "unknown", Reason: "refusal", ResponseID: id}
	}
	var first, last string
	if d.Settings.Protocol == "chat" {
		first = fmt.Sprintf(`data: {"id":%q,"model":%q,"choices":[{"index":0,"delta":{"content":%q},"finish_reason":"stop"}]}`, id, model, answer)
		last = "data: [DONE]"
	} else {
		first = fmt.Sprintf(`data: {"type":"response.output_text.delta","sequence_number":0,"response_id":%q,"item_id":"m","output_index":0,"content_index":0,"delta":%q}`, id, answer)
		last = fmt.Sprintf(`data: {"type":"response.completed","sequence_number":1,"response":{"id":%q,"model":%q,"status":"completed","output":[{"id":"m","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":%q}]}]}}`, id, model, answer)
	}
	raw := first + "\n\n"
	if scenario != "interrupted" {
		raw += last + "\n\n"
	}
	return parseProbeStream(d.Settings.Protocol, input.Model, []byte(raw))
}
