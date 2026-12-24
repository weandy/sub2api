package candy

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

var (
	ErrInvalid   = errors.New("invalid offline observation or settings")
	ErrConflict  = errors.New("rule changed, paused or already exists")
	ErrTiming    = errors.New("observation out of order or before the next eligible time")
	ErrDuplicate = errors.New("observation identifier already recorded")
	identifier   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/+-]{0,127}$`)
)

type Settings struct {
	Enabled         bool   `json:"enabled"`
	Effort          string `json:"effort"`
	IntervalMinutes int    `json:"interval_minutes"`
	FirstSeconds    int    `json:"first_seconds"`
	SecondSeconds   int    `json:"second_seconds"`
	WindowMinutes   int    `json:"window_minutes"`
	CooldownMinutes int    `json:"cooldown_minutes"`
	EstimateMicros  int64  `json:"estimate_micros"`
}

func Defaults() Settings {
	return Settings{Effort: "high", IntervalMinutes: 60, FirstSeconds: 30, SecondSeconds: 60, WindowMinutes: 10, CooldownMinutes: 15, EstimateMicros: 30000}
}

func (s Settings) Valid() bool {
	switch s.Effort {
	case "low", "medium", "high", "xhigh":
	default:
		return false
	}
	return s.IntervalMinutes >= 1 && s.IntervalMinutes <= 1440 && s.WindowMinutes >= 1 && s.WindowMinutes <= 60 &&
		s.FirstSeconds >= 1 && s.FirstSeconds <= 3600 && s.SecondSeconds >= 1 && s.SecondSeconds <= 3600 &&
		s.FirstSeconds+s.SecondSeconds < s.WindowMinutes*60 && s.CooldownMinutes >= 1 && s.CooldownMinutes <= 1440 &&
		s.EstimateMicros >= 1 && s.EstimateMicros <= 10000000
}

// Target describes an account-direct offline fixture, not a group routing decision.
type Target struct {
	AccountID int64  `json:"account_id"`
	Model     string `json:"model"`
	Mapped    string `json:"mapped"`
	Protocol  string `json:"protocol"`
	Auth      string `json:"auth"`
	Version   string `json:"version"`
}

func ValidModel(model string) bool { return identifier.MatchString(model) }

type Rule struct {
	ID       int64    `json:"id"`
	Revision int64    `json:"revision"`
	Target   Target   `json:"target"`
	Settings Settings `json:"settings"`
	State    State    `json:"state"`
}

type Budget struct {
	Revision      int64 `json:"revision"`
	DailyMicros   int64 `json:"daily_micros"`
	RoutineMicros int64 `json:"routine_micros"`
}

func (b Budget) Valid() bool {
	return b.Revision > 0 && b.DailyMicros >= 0 && b.DailyMicros <= 10000000 && b.RoutineMicros >= 0 && b.RoutineMicros <= b.DailyMicros
}

type Overview struct {
	Models         []string `json:"models"`
	Rules          []Rule   `json:"rules"`
	Defaults       Settings `json:"defaults"`
	Prompt         string   `json:"prompt"`
	Version        string   `json:"version"`
	Budget         Budget   `json:"budget"`
	ForecastMicros int64    `json:"forecast_micros"`
}

// Sample is an operator-provided fixture. Text and the external sample key are never stored.
type Sample struct {
	Key     string    `json:"key"`
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome"`
	Text    string    `json:"text"`
}

type Result struct {
	ID         int64      `json:"id"`
	Revision   int64      `json:"revision"`
	At         time.Time  `json:"at"`
	Purpose    string     `json:"purpose"`
	Verdict    string     `json:"verdict"`
	Reason     string     `json:"reason"`
	Answer     string     `json:"answer"`
	Step       int        `json:"step"`
	EventStart *time.Time `json:"event_start,omitempty"`
	Confirmed  bool       `json:"confirmed"`
	Target     Target     `json:"target"`
	Effort     string     `json:"effort"`
}

type State struct {
	Last     *time.Time `json:"last,omitempty"`
	Passed   *time.Time `json:"passed,omitempty"`
	First    *time.Time `json:"first,omitempty"`
	Deadline *time.Time `json:"deadline,omitempty"`
	Next     *time.Time `json:"next,omitempty"`
	Wrong    int        `json:"wrong"`
}

func (s *State) Expire(now time.Time) {
	if s.Deadline != nil && now.After(*s.Deadline) {
		s.Wrong, s.Deadline, s.Next, s.First = 0, nil, nil, nil
	}
}

type Counts struct {
	Correct      int `json:"correct"`
	Wrong        int `json:"wrong"`
	Unknown      int `json:"unknown"`
	Availability int `json:"availability"`
	Confirmed    int `json:"confirmed"`
	Diagnostics  int `json:"diagnostics"`
	Followups    int `json:"followups"`
}

type History struct {
	Items  []Result `json:"items"`
	Counts Counts   `json:"counts"`
	More   bool     `json:"more"`
}

type Store interface {
	Overview(ctx context.Context, accountID int64) (Overview, error)
	SaveBudget(ctx context.Context, b Budget) (Budget, error)
	SaveRule(ctx context.Context, rule Rule) (Rule, error)
	Record(ctx context.Context, rule Rule, diagnostic bool, samples []Sample) ([]Result, error)
	History(ctx context.Context, accountID, ruleID int64, days, page int) (History, error)
}

func grade(s Sample) (verdict, answer, reason string, err error) {
	switch s.Outcome {
	case "complete":
		if strings.TrimSpace(s.Text) == "" {
			return "availability", "", "empty", nil
		}
		verdict, answer = Judge(s.Text)
		if verdict == "unknown" {
			return verdict, "", "ambiguous", nil
		}
		return verdict, answer, "integer", nil
	case "timeout", "interrupted", "auth", "rate_limit", "http_error", "empty", "protocol_error":
		return "availability", "", s.Outcome, nil
	case "refusal", "truncated", "mismatch", "replay", "retried", "unverified":
		return "unknown", "", s.Outcome, nil
	default:
		return "", "", "", ErrInvalid
	}
}

// Apply uses the offline evidence clock. A delayed import must never reuse a live
// wall-clock view of the sequence. A diagnostic cannot advance or reset it.
func (r *Rule) Apply(sample Sample, diagnostic bool, now time.Time) (Result, error) {
	at := sample.At.UTC().Truncate(time.Microsecond)
	if !identifier.MatchString(sample.Key) || at.After(now) || at.Before(now.Add(-30*24*time.Hour)) {
		return Result{}, ErrInvalid
	}
	verdict, answer, reason, err := grade(sample)
	if err != nil {
		return Result{}, err
	}
	out := Result{Revision: r.Revision, At: at, Purpose: "diagnostic", Verdict: verdict, Answer: answer, Reason: reason, Target: r.Target, Effort: r.Settings.Effort}
	if diagnostic {
		return out, nil
	}
	if !r.Settings.Enabled {
		return Result{}, ErrConflict
	}
	state := &r.State
	state.Expire(at)
	if (state.Last != nil && !at.After(*state.Last)) || (state.Next != nil && at.Before(*state.Next)) {
		return Result{}, ErrTiming
	}
	state.Last = &at
	state.Next = nil
	out.Purpose = "routine"
	if state.Deadline != nil {
		out.Purpose = "confirmation"
		out.EventStart = state.First
		out.Step = state.Wrong + 1
	}

	switch {
	case verdict == "correct":
		*state = State{Last: &at, Passed: &at}
	case state.Wrong == 3:
		// The original observation stays flagged until a regular pass or a new revision.
		out.EventStart = state.First
	case verdict == "wrong":
		state.Wrong++
		out.Step = state.Wrong
		delay := r.Settings.SecondSeconds
		if state.Wrong == 1 {
			delay = r.Settings.FirstSeconds
			deadline := at.Add(time.Duration(r.Settings.WindowMinutes) * time.Minute)
			state.First, state.Deadline = &at, &deadline
		}
		out.EventStart = state.First
		if state.Wrong == 3 {
			state.Deadline = nil
			out.Confirmed = true
		} else {
			next := at.Add(time.Duration(delay) * time.Second)
			state.Next = &next
			if next.After(*state.Deadline) {
				state.Expire(next)
			}
		}
	default:
		*state = State{Last: &at, Passed: state.Passed}
	}
	if verdict == "availability" {
		next := at.Add(time.Duration(r.Settings.CooldownMinutes) * time.Minute)
		state.Next = &next
	}
	return out, nil
}
