package candy

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"time"
)

type ShadowSettings struct {
	Revision    int64 `json:"revision"`
	Enabled     bool  `json:"enabled"`
	Sample      int   `json:"sample_percent"`
	Drill       bool  `json:"drill"`
	BackupFresh int   `json:"backup_fresh_minutes"`
	Fresh       int   `json:"fresh_minutes"`
	Spare       int   `json:"min_spare"`
	Samples     int64 `json:"min_samples"`
}

type cacheProof struct {
	Hits    int64 `json:"hits"`
	Total   int64 `json:"total"`
	Samples int64 `json:"samples"`
}

func (c cacheProof) valid() bool {
	return c.Hits >= 0 && c.Hits <= c.Total && c.Total <= 1e15 && c.Samples > 0 && c.Samples <= c.Total
}

type supplyMessage struct {
	Plan         int64      `json:"plan_id"`
	Revision     int64      `json:"revision"`
	Evidence     string     `json:"evidence"`
	Version      int64      `json:"version"`
	Measured     time.Time  `json:"measured_at"`
	Until        time.Time  `json:"valid_until"`
	Domain       string     `json:"domain"`
	Baseline     bool       `json:"baseline"`
	Discount     bool       `json:"discount_verified"`
	Price        int64      `json:"price_micros"`
	Limit        int64      `json:"limit_micros"`
	Market       cacheProof `json:"market"`
	Continuation cacheProof `json:"continuation"`
}

func (t *probeTx) importSupply(scope FeedScope, m supplyMessage) error {
	m.Domain = strings.ToLower(m.Domain)
	switch m.Domain {
	case "unknown", "none", "null", "na", "n/a", "-", "unset", "default":
		return ErrInvalid
	}
	if m.Plan < 1 || m.Revision < 1 || m.Version < 1 || !routeDigest.MatchString(m.Evidence) ||
		!identifier.MatchString(m.Domain) || !m.Market.valid() || !m.Continuation.valid() ||
		m.Price <= 0 || m.Limit <= 0 || m.Price > maxReceiptMicros || m.Limit > maxReceiptMicros ||
		m.Measured.After(t.now) || !m.Until.After(t.now) || m.Until.Sub(m.Measured) > 24*time.Hour {
		return ErrInvalid
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	var accepted bool
	return t.row(`INSERT INTO candy_shadow_supply AS s(plan_id,revision,evidence,version,measured_at,proof)
 SELECT p.id,p.revision,p.evidence,$4,$5,$6 FROM candy_probe_plans p LEFT JOIN candy_probe_grants g
 ON g.account_id=p.account_id AND g.binding=p.settings->>'binding'
 WHERE p.id=$1 AND p.revision=$2 AND p.evidence=$3 AND p.account_id=$7 AND NOT p.archived
 AND ((p.settings->>'identity'='account' AND $8='account' AND $9='account/'||p.account_id::text)
 OR (coalesce(p.settings->>'identity','')<>'account' AND g.issuer=$8 AND g.subject_ref=$9 AND NOT g.revoked
 AND g.valid_until>$10 AND (p.settings->>'identity'='dedicated' OR g.feed_until>$10)))
 ON CONFLICT(plan_id) DO UPDATE SET revision=excluded.revision,evidence=excluded.evidence,version=excluded.version,
 measured_at=excluded.measured_at,proof=excluded.proof,received_at=clock_timestamp()
 WHERE s.revision<excluded.revision OR (s.revision=excluded.revision AND s.version<excluded.version AND s.measured_at<=excluded.measured_at)
 RETURNING true`, m.Plan, m.Revision, m.Evidence, m.Version, m.Measured, string(raw), scope.Account, scope.Issuer, scope.Subject, t.now).Scan(&accepted)
}

type shadowScope struct {
	account, group          int64
	model, protocol, effort string
}

type shadowProof struct {
	Plan       int64          `json:"plan"`
	Revision   int64          `json:"revision"`
	Event      int64          `json:"event,omitempty"`
	Confirmed  *time.Time     `json:"confirmed,omitempty"`
	Deadline   *time.Time     `json:"deadline,omitempty"`
	Correct    *time.Time     `json:"correct,omitempty"`
	Supply     *supplyMessage `json:"supply,omitempty"`
	ValidUntil time.Time      `json:"valid_until"`
	Updated    time.Time      `json:"updated"`
	Mapped     string         `json:"mapped,omitempty"`
	Block      string         `json:"block,omitempty"`
}

type ShadowCandidate struct {
	Account  int64     `json:"account"`
	Updated  time.Time `json:"updated"`
	Known    bool      `json:"known"`
	Capacity int       `json:"capacity"`
	Used     int       `json:"used"`
	Waiting  int       `json:"waiting"`
}

const MaxShadowCandidates = 16

type ShadowOrder struct {
	Path       string            `json:"path"`
	Remaining  int               `json:"remaining"`
	Candidates []ShadowCandidate `json:"candidates,omitempty"`
}

type shadowSnapshot struct {
	at      time.Time
	configs map[int64]ShadowSettings
	proofs  map[shadowScope]shadowProof
}

type Shadow struct {
	current atomic.Pointer[shadowSnapshot]
	queue   chan *ShadowAttempt
	dropped atomic.Uint64
}

func (s *Shadow) active(account int64) *shadowSnapshot {
	if s == nil {
		return nil
	}
	snap := s.current.Load()
	if snap == nil || !snap.configs[account].Enabled || time.Since(snap.at) > 15*time.Second {
		return nil
	}
	return snap
}

func (s *Shadow) Watching(account int64) bool { return s.active(account) != nil }

// Keep only normalized plan keys. Never enqueue the client payload, a session ID,
// a raw model string or an account object.
type ShadowAttempt struct {
	shadow               *Shadow
	snap                 *shadowSnapshot
	scope                shadowScope
	updated              time.Time
	entry, block, mapped string
	at                   time.Time
	order                ShadowOrder
}

func (s *Shadow) Begin(account, group int64, updated time.Time, model, entry string, order ShadowOrder) *ShadowAttempt {
	snap := s.active(account)
	if snap == nil || rand.IntN(100) >= snap.configs[account].Sample {
		return nil
	}
	a := &ShadowAttempt{shadow: s, snap: snap, at: time.Now(), updated: updated, entry: entry, order: order}
	a.scope.account, a.scope.group = account, group
	a.SetTurnModel(model)
	return a
}

func (a *ShadowAttempt) SetTurnModel(model string) {
	a.scope.model = ""
	if ValidModel(model) {
		a.scope.model = strings.Clone(model)
	}
}

func (a *ShadowAttempt) Submit(protocol, effort, mapped, block string) {
	if a == nil {
		return
	}
	a.scope.protocol = protocol
	switch effort {
	case "low", "medium", "high", "xhigh":
		a.scope.effort = strings.Clone(effort)
	}
	if ValidModel(mapped) {
		a.mapped = strings.Clone(mapped)
	}
	a.block = block
	select {
	case a.shadow.queue <- a:
	default:
		a.shadow.dropped.Add(1)
	}
}

type shadowCheck struct {
	Proof  shadowProof `json:"proof"`
	Reason string      `json:"reason"`
}

type shadowDrill struct {
	Outcome  string `json:"outcome"`
	Reason   string `json:"reason"`
	Proposed int64  `json:"proposed"`
	Spare    bool   `json:"spare"`
}

func (s ShadowSettings) backupTTL() time.Duration {
	minutes := s.BackupFresh
	if minutes == 0 {
		minutes = s.Fresh
	}
	return time.Duration(minutes) * time.Minute
}

type shadowDecision struct {
	Drill    *shadowDrill   `json:"drill,omitempty"`
	At       time.Time      `json:"at"`
	Snapshot time.Time      `json:"snapshot"`
	Settings ShadowSettings `json:"settings"`
	Entry    string         `json:"entry"`
	Group    int64          `json:"group"`
	Model    string         `json:"model,omitempty"`
	Protocol string         `json:"protocol,omitempty"`
	Effort   string         `json:"effort,omitempty"`
	Actual   int64          `json:"actual"`
	Proposed int64          `json:"proposed"`
	Outcome  string         `json:"outcome"`
	Reason   string         `json:"reason"`
	Source   shadowProof    `json:"source"`
	Order    ShadowOrder    `json:"order"`
	Checks   []shadowCheck  `json:"checks,omitempty"`
}

func (p shadowProof) eligible(at, updated time.Time) string {
	switch {
	case p.Plan == 0:
		return "unmatched"
	case p.Block != "":
		return p.Block
	case p.Updated.IsZero() || !p.Updated.Equal(updated) || !at.Before(p.ValidUntil):
		return "route"
	case p.Supply == nil || !at.Before(p.Supply.Until) || at.Before(p.Supply.Measured):
		return "supply"
	case !p.Supply.Baseline:
		return "baseline"
	}
	return ""
}

func (d shadowDecision) check(c ShadowCandidate, p shadowProof) string {
	if c.Account == d.Actual {
		return "same_account"
	}
	if p.Event != 0 {
		return "risk"
	}
	if reason := p.eligible(d.At, c.Updated); reason != "" {
		return reason
	}
	s := p.Supply
	switch {
	case p.Mapped == "" || p.Mapped != d.Source.Mapped:
		return "route"
	case p.Correct == nil || d.At.Before(*p.Correct) || d.At.Sub(*p.Correct) >= d.Settings.backupTTL():
		return "quality"
	case strings.EqualFold(s.Domain, d.Source.Supply.Domain):
		return "same_domain"
	case s.Price > s.Limit || s.Price > d.Source.Supply.Limit:
		return "price"
	case !s.Discount:
		return "discount"
	case s.Market.Samples < d.Settings.Samples || s.Continuation.Samples < d.Settings.Samples:
		return "samples"
	case s.Market.Hits*10 < s.Market.Total*9:
		return "market"
	case s.Continuation.Hits*10 < s.Continuation.Total*9:
		return "continuation"
	case !c.Known || c.Used < 0 || c.Waiting < 0 || c.Capacity <= 0:
		return "load"
	case c.Waiting > 0 || c.Capacity-c.Used < d.Settings.Spare:
		return "capacity"
	}
	return "eligible"
}

// decide uses the snapshot visible before forwarding, even for long streams.
func (a *ShadowAttempt) decide() shadowDecision {
	d := a.evaluate(false)
	if !d.Settings.Drill {
		return d
	}
	// Change only the incident precondition. Never synthesize a probe result.
	simulated := a.evaluate(true)
	d.Drill = &shadowDrill{Outcome: simulated.Outcome, Reason: simulated.Reason, Proposed: simulated.Proposed}
	if a.block == "" && a.order.Path != "" {
		d.Order = a.order
		for _, c := range a.order.Candidates {
			if c.Account != d.Actual && c.Known && c.Waiting == 0 && c.Used >= 0 && c.Capacity-c.Used >= d.Settings.Spare {
				d.Drill.Spare = true
				break
			}
		}
		if len(simulated.Checks) > 0 {
			d.Checks = simulated.Checks
			d.Source.Supply = simulated.Source.Supply
		}
	}
	return d
}

func (a *ShadowAttempt) evaluate(drill bool) shadowDecision {
	k := a.scope
	p := a.snap.proofs[k]
	d := shadowDecision{At: a.at, Snapshot: a.snap.at, Settings: a.snap.configs[k.account], Entry: a.entry,
		Group: k.group, Actual: k.account, Proposed: k.account, Source: p, Outcome: "unknown"}
	if p.Plan != 0 {
		d.Model, d.Protocol, d.Effort = k.model, k.protocol, k.effort
	}
	switch {
	case a.block != "":
		d.Reason = a.block
		if a.block == "bound" || a.block == "sticky" || a.block == "websocket" || a.block == "wait" {
			d.Outcome = "keep"
		}
	case p.Plan == 0:
		d.Reason = "unmatched"
	case p.Block == "inactive" || p.Block == "review":
		d.Reason = p.Block
	case !drill && (p.Confirmed == nil || p.Event == 0):
		d.Outcome, d.Reason = "keep", "no_event"
		d.Source.Supply = nil
	case !drill && (p.Confirmed.After(a.at) || p.Deadline == nil || !a.at.Before(*p.Deadline)):
		d.Reason = "expired"
	case p.Block != "":
		d.Reason = p.Block
	case a.mapped != p.Mapped:
		d.Reason = "route"
	case a.order.Path == "":
		d.Reason = "missing_order"
	default:
		if reason := p.eligible(a.at, a.updated); reason != "" {
			d.Reason = reason
			return d
		}
		d.Order = a.order
		d.Outcome, d.Reason = "keep", "no_alternative"
		for _, c := range a.order.Candidates {
			k.account = c.Account
			candidate := a.snap.proofs[k]
			reason := d.check(c, candidate)
			d.Checks = append(d.Checks, shadowCheck{candidate, reason})
			switch reason {
			case "eligible":
				d.Outcome, d.Reason, d.Proposed = "switch", "eligible", c.Account
				return d
			case "same_account", "same_domain", "price", "discount", "market", "continuation", "capacity", "risk":
			default:
				d.Outcome = "unknown"
			}
			if len(d.Checks) == 1 {
				d.Reason = reason
			}
		}
		if a.order.Remaining > len(a.order.Candidates) {
			d.Outcome, d.Reason = "unknown", "truncated"
		}
	}
	return d
}
