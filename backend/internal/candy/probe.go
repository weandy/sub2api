package candy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Resolve reads the actual account path. When acquire is true the caller owns
// the returned slot until Release, including failed authorization and cancellation.
type ProbeResolver interface {
	Resolve(context.Context, int64, ProbeSettings, bool) ProbeRoute
}

type ProbeRoute struct {
	Quote                        *ProbeQuote
	AccountUpdatedAt             time.Time
	Mapped, Fingerprint, Blocked string
	RequestIDHeader              string
	CredentialMatches            func(issuer, subject string) bool
	VerifiedAt                   *time.Time
	Check                        func(context.Context, *sql.Tx) bool
	CheckSnapshot                func(context.Context, *sql.Tx) bool
	Send                         func(ctx context.Context, correlation string) (ProbeResult, string)
	Release                      func()
}

type Probes struct {
	Shadow Shadow
	db     *sql.DB
	routes ProbeResolver
}

func NewProbes(db *sql.DB, routes ProbeResolver) *Probes { return &Probes{db: db, routes: routes} }

const defaultMissingLimit = 3

type ProbeSettings struct {
	QuestionVersion string `json:"question_version,omitempty"`
	MissingLimit    int    `json:"missing_limit,omitempty"`
	Identity        string `json:"identity,omitempty"`
	Settings
	Group         int64  `json:"group"`
	Model         string `json:"model"`
	Protocol      string `json:"protocol"`
	Binding       string `json:"binding"`
	Offset        int    `json:"offset"`
	JitterPercent int    `json:"jitter_percent"`
	Timeout       int    `json:"timeout"`
	Output        int    `json:"output"`
	Limit         int64  `json:"limit"`
}

func (s ProbeSettings) valid() bool {
	validIdentity := s.Identity == "" || (s.Identity == "account" && s.Binding == "") || s.Identity == "dedicated"
	return validIdentity && (s.MissingLimit == 0 || s.MissingLimit >= 2 && s.MissingLimit <= 10) &&
		(s.QuestionVersion == "" || s.QuestionVersion == ProbeVersion) && s.Valid() && s.Group > 0 && ValidModel(s.Model) && (s.Binding == "" || identifier.MatchString(s.Binding)) &&
		(s.Protocol == "chat" || s.Protocol == "responses") && s.Offset >= 0 && s.Offset < s.IntervalMinutes &&
		s.JitterPercent >= 0 && s.JitterPercent <= 30 &&
		s.Timeout >= 1 && s.Timeout <= 180 && s.Output >= 128 && s.Output <= 4096 && s.Limit >= 1 && s.Limit <= 10000000
}

// LastProbe exposes only normalized diagnostic fields, never raw text or identifiers.
type LastProbe struct {
	Verdict   string    `json:"verdict"`
	Reason    string    `json:"reason"`
	Answer    string    `json:"answer"`
	Cost      string    `json:"cost_status"`
	Completed time.Time `json:"completed_at"`
}

type ProbePlan struct {
	Last           *LastProbe    `json:"last,omitempty"`
	MeteringPaused bool          `json:"metering_paused"`
	MissingStreak  int           `json:"missing_streak"`
	ID             int64         `json:"id"`
	Account        int64         `json:"account_id"`
	Revision       int64         `json:"revision"`
	Settings       ProbeSettings `json:"settings"`
	Evidence       string        `json:"evidence"`
	State          SimState      `json:"state"`
	Next           *time.Time    `json:"next_at"`
	Blocked        string        `json:"blocked"`
	Archived       bool          `json:"archived"`
	Calibrated     bool          `json:"calibrated"`
}

type ProbeEdit struct {
	ID       int64         `json:"id"`
	Revision int64         `json:"revision"`
	Settings ProbeSettings `json:"settings"`
	Evidence string        `json:"evidence"`
	Archive  bool          `json:"archive"`
	Pause    bool          `json:"pause"`
}

type Preflight struct {
	ManualBlocked string `json:"manual_blocked"`
	Preview
	Route           string     `json:"route"`
	RequestIDHeader string     `json:"request_id_header"`
	VerifiedAt      *time.Time `json:"verified_account_at"`
	FeedUntil       *time.Time `json:"feed_until"`
	Until           *time.Time `json:"until"`
	Issuer          string     `json:"issuer"`
	subject         string
}

const probePolicy = `SELECT revision,probe_usd_daily,probe_usd_routine,probe_enabled,probe_auto,probe_manual,
 probe_concurrency,probe_pending_hours,probe_epoch,probe_frozen FROM candy_budget WHERE singleton`

type probeTx struct{ *budgetTx }

// The same singleton serializes budget edits, intent creation and settlement.
// Network calls and account lookups are always outside this transaction.
func (s *Probes) write(ctx context.Context, fn func(*probeTx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t := &probeTx{&budgetTx{Tx: tx, ctx: ctx}}
	if err = readPolicy(t.row(probePolicy+" FOR UPDATE"), &t.policy); err != nil {
		return err
	}
	if err = t.clock(); err != nil {
		return err
	}
	if err = fn(t); errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	} else if err != nil {
		return err
	}
	return tx.Commit()
}

const probeFields = `p.id,p.account_id,p.revision,p.settings,p.evidence,p.state,p.next_at,p.blocked,p.archived,p.enabled,
 EXISTS(SELECT 1 FROM candy_probe_attempts a WHERE a.plan_id=p.id AND a.evidence=p.evidence AND a.purpose='diagnostic'
 AND a.intent_at>COALESCE((SELECT probe_calibration_after FROM candy_budget WHERE singleton),'-infinity'::timestamptz)
 AND NOT EXISTS(SELECT 1 FROM candy_probe_receipts b WHERE b.id=a.receipt_id AND b.no_charge)
 AND a.verdict IN ('correct','wrong') AND a.actual IS NOT NULL AND a.actual<=a.reserved
 AND ((a.currency='CNY' AND a.receipt_id IS NOT NULL AND coalesce(p.settings->>'identity','')='')
 OR (a.currency='USD' AND a.actual>0 AND a.price_version<>''
 AND ((a.cost_status='usage' AND a.usage IS NOT NULL) OR (a.cost_status='conservative' AND a.actual=a.reserved))
 AND NOT EXISTS (SELECT 1 FROM candy_probe_attempts newer WHERE newer.plan_id=a.plan_id AND newer.id>a.id
 AND newer.evidence=a.evidence AND newer.cost_status='overrun')))),
 (SELECT json_agg(recent ORDER BY id DESC) FROM (
  SELECT id,verdict,reason,answer,cost_status,completed_at,settings->'missing_limit' AS missing_limit FROM candy_probe_attempts
  WHERE plan_id=p.id AND evidence=p.evidence AND sent_at IS NOT NULL AND completed_at IS NOT NULL
  ORDER BY id DESC LIMIT 10
 ) recent)`

func scanProbe(row interface{ Scan(...any) error }) (ProbePlan, error) {
	var p ProbePlan
	var cfg, state, history []byte
	var enabled bool
	if err := row.Scan(&p.ID, &p.Account, &p.Revision, &cfg, &p.Evidence, &state, &p.Next, &p.Blocked, &p.Archived, &enabled, &p.Calibrated, &history); err != nil {
		return p, err
	}
	if err := json.Unmarshal(cfg, &p.Settings); err != nil {
		return p, err
	}
	if len(history) > 0 {
		var recent []struct {
			LastProbe
			MissingLimit int `json:"missing_limit"`
		}
		if err := json.Unmarshal(history, &recent); err != nil {
			return p, err
		}
		p.Last = &recent[0].LastProbe
		for _, attempt := range recent {
			if attempt.Cost != "conservative" {
				break
			}
			p.MissingStreak++
		}
		// Each attempt snapshots the threshold then in force. Raising it
		// after a pause cannot re-arm a plan without metered evidence.
		for i, attempt := range recent[:p.MissingStreak] {
			if attempt.MissingLimit > 0 && p.MissingStreak-i >= attempt.MissingLimit {
				p.MeteringPaused = true
				break
			}
		}
	}
	if p.Settings.Identity != "" {
		if p.Settings.MissingLimit == 0 {
			p.Settings.MissingLimit = defaultMissingLimit
		}
		p.MeteringPaused = p.MeteringPaused || p.MissingStreak >= p.Settings.MissingLimit
		if p.Settings.QuestionVersion != ProbeVersion {
			p.Calibrated = false
		}
	}
	p.Settings.Enabled = enabled
	return p, json.Unmarshal(state, &p.State)
}

func (t *probeTx) plan(id int64) (ProbePlan, error) {
	return scanProbe(t.row("SELECT "+probeFields+" FROM candy_probe_plans p WHERE p.id=$1 FOR UPDATE", id))
}

func (s *Probes) Preflight(ctx context.Context, account int64, cfg ProbeSettings) (Preflight, error) {
	if account <= 0 || !cfg.valid() {
		return Preflight{}, ErrInvalid
	}
	route := s.routes.Resolve(ctx, account, cfg, false)
	var pre Preflight
	err := s.write(ctx, func(t *probeTx) error {
		var err error
		pre, err = t.check(account, cfg, route)
		if err != nil || pre.Blocked != "" {
			return err
		}
		if !t.policy.Enabled || !t.policy.Manual || t.policy.Frozen != "" {
			pre.ManualBlocked = "manual_off"
			return nil
		}
		var held int64
		var ordinary int64
		var pending bool
		if err = t.row(`SELECT coalesce(sum(usd_pending+usd_settled),0),coalesce(sum(usd_routine_pending+usd_routine_settled),0),
 EXISTS(SELECT 1 FROM candy_probe_attempts WHERE account_id=$1 AND purpose='diagnostic' AND currency='USD'
 AND (completed_at IS NULL OR (intent_at IS NOT NULL AND actual IS NULL)))
 FROM candy_probe_days WHERE day=$2`, account, t.now.In(beijing).Format(time.DateOnly)).Scan(&held, &ordinary, &pending); err != nil {
			return err
		}
		if pending {
			pre.ManualBlocked = "pending_diagnostic"
		} else if held+pre.Reserve > t.policy.DailyMicros || ordinary+pre.Reserve > t.policy.RoutineMicros {
			pre.ManualBlocked = "budget"
		}
		return nil
	})
	return pre, err
}

func (t *probeTx) check(account int64, cfg ProbeSettings, route ProbeRoute) (Preflight, error) {
	return t.checkGrant(account, cfg, route, " FOR SHARE")
}

func (t *probeTx) checkGrant(account int64, cfg ProbeSettings, route ProbeRoute, lock string) (Preflight, error) {
	p := Preflight{Preview: Preview{Binding: cfg.Binding, Mapped: route.Mapped, Blocked: route.Blocked}, Route: route.Fingerprint,
		RequestIDHeader: route.RequestIDHeader, VerifiedAt: route.VerifiedAt}
	if p.Blocked != "" {
		return p, nil
	}
	if route.Fingerprint == "" || !ValidModel(route.Mapped) {
		p.Blocked = "mapping_error"
		return p, nil
	}
	if cfg.Identity == "dedicated" && cfg.Binding == "" {
		// An operator needs the preview fingerprint before provisioning a binding.
		p.Blocked = "grant_missing"
		return p, nil
	}
	if cfg.Identity == "account" {
		p.Issuer = "account"
		p.subject = fmt.Sprintf("account/%d", account)
		return t.checkQuote(p, account, cfg, route)
	}
	var fingerprint string
	var revoked bool
	var feed time.Time
	var verified *time.Time
	err := t.row(`SELECT route_hash,issuer,subject_ref,price_version,cap_micros,valid_until,feed_until,revoked,verified_account_at
 FROM candy_probe_grants WHERE account_id=$1 AND binding=$2`+lock, account, cfg.Binding).
		Scan(&fingerprint, &p.Issuer, &p.subject, &p.Version, &p.Reserve, &p.Until, &feed, &revoked, &verified)
	if errors.Is(err, sql.ErrNoRows) {
		p.Blocked = "grant_missing"
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if err = t.clock(); err != nil {
		return p, err
	}
	deadline := t.now.Add(time.Duration(cfg.Timeout+5) * time.Second)
	p.FeedUntil = &feed
	switch {
	case cfg.Binding == "" || revoked || !identifier.MatchString(p.Issuer) || !identifier.MatchString(p.subject) || !identifier.MatchString(p.Version) || !p.Until.After(deadline):
		p.Blocked = "grant_expired"
	case fingerprint != route.Fingerprint:
		p.Blocked = "target_changed"
	case route.RequestIDHeader != "" && ((p.Issuer == "oauth") != (route.VerifiedAt == nil)):
		p.Blocked = "probe_credential"
	case p.Issuer == "a6" && route.RequestIDHeader != "X-Oneapi-Request-Id":
		p.Blocked = "billing_header"
	case route.CredentialMatches != nil && !route.CredentialMatches(p.Issuer, p.subject):
		p.Blocked = "probe_credential"
	case route.VerifiedAt != nil && (verified == nil || !verified.Equal(*route.VerifiedAt)):
		p.Blocked = "snapshot"
	case cfg.Identity == "" && !feed.After(deadline):
		p.Blocked = "feed"
	case cfg.Identity == "" && p.Reserve > cfg.Limit:
		p.Blocked = "limit_exceeded"
	}
	if p.Blocked != "" {
		return p, nil
	}
	if cfg.Identity == "dedicated" {
		p.FeedUntil = nil
		return t.checkQuote(p, account, cfg, route)
	}
	data, err := json.Marshal([]any{Version, Prompt, account, cfg.Group, cfg.Model, cfg.Protocol, cfg.Effort, cfg.Output, p.Route, p.Mapped, p.Issuer, p.subject, cfg.Binding, p.Version, p.Reserve})
	if err != nil {
		return p, err
	}
	p.Evidence = hash(string(data))
	var overdue, cooling bool
	err = t.row(`SELECT EXISTS(SELECT 1 FROM candy_probe_attempts WHERE issuer=$1 AND actual IS NULL AND intent_at<$2),
 EXISTS(SELECT 1 FROM candy_probe_attempts WHERE account_id=$3 AND cooldown_until>$4)`, p.Issuer, t.now.Add(-time.Duration(t.policy.PendingHours)*time.Hour), account, t.now).Scan(&overdue, &cooling)
	if overdue {
		p.Blocked = "overdue"
	} else if cooling {
		p.Blocked = "cooldown"
	}
	return p, err
}
