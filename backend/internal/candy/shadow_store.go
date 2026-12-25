package candy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"time"
)

const shadowConfigs = `SELECT DISTINCT ON(account_id) account_id,enabled,settings FROM candy_shadow_settings ORDER BY account_id,revision DESC`

func (s *Probes) SaveShadow(ctx context.Context, account, actor int64, cfg ShadowSettings) error {
	if account <= 0 || actor <= 0 || cfg.Revision < 0 || cfg.Revision >= 1<<53 || cfg.BackupFresh < 0 || cfg.BackupFresh > 1440 || cfg.Fresh < 1 || cfg.Fresh > 1440 || cfg.Sample < 1 || cfg.Sample > 100 || cfg.Spare < 1 || cfg.Spare > 1000 || cfg.Samples < 1 || cfg.Samples > 1000000 {
		return ErrInvalid
	}
	cfg.Revision++
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	var saved int64
	err = s.db.QueryRowContext(ctx, `INSERT INTO candy_shadow_settings(account_id,revision,enabled,settings,actor_id)
 SELECT $1,$2,$3,$4,$5 WHERE coalesce((SELECT max(revision) FROM candy_shadow_settings WHERE account_id=$1),0)+1=$2
 AND (NOT $3 OR EXISTS(SELECT 1 FROM candy_probe_plans WHERE account_id=$1 AND NOT archived))
 ON CONFLICT DO NOTHING RETURNING revision`, account, cfg.Revision, cfg.Enabled, string(raw), actor).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	return err
}

type ShadowView struct {
	DrillAssessed  int64           `json:"drill_assessed"`
	DrillTotal     int64           `json:"drill_total"`
	DrillSwitch    int64           `json:"drill_switch"`
	DrillUnknown   int64           `json:"drill_unknown"`
	DrillSpare     int64           `json:"drill_spare"`
	Settings       ShadowSettings  `json:"settings"`
	ActiveRevision int64           `json:"active_revision"`
	Updated        *time.Time      `json:"updated"`
	Dropped        uint64          `json:"dropped"`
	Total          int64           `json:"total"`
	Switch         int64           `json:"switch"`
	Keep           int64           `json:"keep"`
	Unknown        int64           `json:"unknown"`
	Items          json.RawMessage `json:"items"`
}

func (s *Probes) ShadowHistory(ctx context.Context, account, plan int64, days int) (ShadowView, error) {
	v := ShadowView{Settings: ShadowSettings{Fresh: 30, BackupFresh: 90, Sample: 10, Spare: 1, Samples: 30}, Dropped: s.Shadow.dropped.Load()}
	if account <= 0 || plan < 0 || (days != 1 && days != 7 && days != 30) {
		return v, ErrInvalid
	}
	if snap := s.Shadow.active(account); snap != nil {
		v.Updated = &snap.at
		v.ActiveRevision = snap.configs[account].Revision
	}
	var cfg, items []byte
	err := s.db.QueryRowContext(ctx, `WITH history AS NOT MATERIALIZED (
 SELECT * FROM candy_shadow_decisions WHERE account_id=$1 AND ($2::bigint=0 OR plan_id=$2)
 AND observed_at>=now()-$3::int*interval '24 hours')
 SELECT (SELECT settings FROM candy_shadow_settings WHERE account_id=$1 ORDER BY revision DESC LIMIT 1),
 count(*),count(*) FILTER(WHERE outcome='switch'),count(*) FILTER(WHERE outcome='keep'),count(*) FILTER(WHERE outcome='unknown'),
 count(*) FILTER(WHERE detail->'drill'->>'outcome'='switch'
  OR (detail->'drill'->>'outcome'='keep' AND detail->'drill'->>'reason' NOT IN ('sticky','bound','wait','websocket'))),
 count(*) FILTER(WHERE detail ? 'drill'),
 count(*) FILTER(WHERE detail->'drill'->>'outcome'='switch'),
 count(*) FILTER(WHERE detail->'drill'->>'outcome'='unknown'),
 count(*) FILTER(WHERE detail->'drill'->>'spare'='true'),
 coalesce((SELECT jsonb_agg(detail ORDER BY observed_at DESC,id DESC) FROM
 (SELECT detail,observed_at,id FROM history ORDER BY observed_at DESC,id DESC LIMIT 50) latest),'[]')
 FROM history`, account, plan, days).Scan(&cfg, &v.Total, &v.Switch, &v.Keep, &v.Unknown, &v.DrillAssessed, &v.DrillTotal, &v.DrillSwitch, &v.DrillUnknown, &v.DrillSpare, &items)
	if err == nil && cfg != nil {
		err = json.Unmarshal(cfg, &v.Settings)
	}
	v.Items = items
	return v, err
}

// Resolve outside the snapshot transaction and only for scopes with a current
// incident or an enabled drill. The second read verifies every route against the same DB snapshot.
func (s *Probes) shadowRoutes(ctx context.Context) (map[int64]ProbeRoute, error) {
	rows, err := s.db.QueryContext(ctx, `WITH active AS (`+shadowConfigs+`)
 SELECT `+probeFields+` FROM candy_probe_plans p JOIN candy_shadow_supply u ON u.plan_id=p.id AND u.revision=p.revision
 WHERE p.enabled AND NOT p.archived AND EXISTS (
 SELECT 1 FROM candy_probe_plans src
 JOIN active ON active.account_id=src.account_id AND active.enabled
 WHERE ((active.settings->>'drill')::boolean OR EXISTS (
 SELECT 1 FROM candy_probe_events e WHERE e.plan_id=src.id AND e.revision=src.revision
 AND e.status='confirmed' AND e.confirmed_at+(active.settings->>'fresh_minutes')::int*interval '1 minute'>now()))
 AND src.enabled AND NOT src.archived
 AND src.settings->>'group'=p.settings->>'group' AND src.settings->>'model'=p.settings->>'model'
 AND src.settings->>'protocol'=p.settings->>'protocol' AND src.settings->>'effort'=p.settings->>'effort')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var plans []ProbePlan
	for rows.Next() {
		p, err := scanProbe(rows)
		if err != nil {
			return nil, err
		}
		plans = append(plans, p)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	routes := make(map[int64]ProbeRoute, len(plans))
	for _, p := range plans {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		routes[p.ID] = s.routes.Resolve(ctx, p.Account, p.Settings, false)
	}
	return routes, nil
}

func (s *Probes) refreshShadow(ctx context.Context) error {
	snap := &shadowSnapshot{at: time.Now(), configs: map[int64]ShadowSettings{}, proofs: map[shadowScope]shadowProof{}}
	rows, err := s.db.QueryContext(ctx, `SELECT account_id,settings FROM (`+shadowConfigs+`) c WHERE enabled`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return err
		}
		var cfg ShadowSettings
		if err = json.Unmarshal(raw, &cfg); err != nil {
			return err
		}
		snap.configs[id] = cfg
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(snap.configs) == 0 {
		s.Shadow.current.Store(nil)
		return nil
	}
	routes, err := s.shadowRoutes(ctx)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t := &probeTx{&budgetTx{Tx: tx, ctx: ctx}}
	if err = readPolicy(t.row(probePolicy), &t.policy); err != nil {
		return err
	}
	rows, err = tx.QueryContext(ctx, `WITH active AS (`+shadowConfigs+`)
 SELECT `+probeFields+` FROM candy_probe_plans p WHERE NOT p.archived AND
 (EXISTS(SELECT 1 FROM active WHERE enabled AND account_id=p.account_id) OR p.enabled)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var plans []ProbePlan
	for rows.Next() {
		p, err := scanProbe(rows)
		if err != nil {
			return err
		}
		plans = append(plans, p)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, p := range plans {
		cfg := p.Settings
		key := shadowScope{p.Account, cfg.Group, cfg.Model, cfg.Protocol, cfg.Effort}
		if _, matched := routes[p.ID]; !matched && !snap.configs[p.Account].Enabled {
			snap.proofs[key] = shadowProof{Plan: p.ID, Revision: p.Revision, Event: p.State.Event, Block: "supply"}
			continue
		}
		proof, err := t.shadowProof(p, routes[p.ID])
		if err != nil {
			return err
		}
		if proof.Confirmed != nil {
			until := proof.Confirmed.Add(time.Duration(snap.configs[p.Account].Fresh) * time.Minute)
			proof.Deadline = &until
		}
		snap.proofs[key] = proof
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.Shadow.current.Store(snap)
	return nil
}

func (t *probeTx) shadowProof(p ProbePlan, route ProbeRoute) (shadowProof, error) {
	proof := shadowProof{Plan: p.ID, Revision: p.Revision, Event: p.State.Event, Updated: route.AccountUpdatedAt, Mapped: route.Mapped}
	if !p.Settings.Enabled || !t.policy.Enabled || !t.policy.Auto || t.policy.Frozen != "" || !p.Calibrated || p.MeteringPaused || p.Blocked != "" {
		proof.Block = "inactive"
		return proof, nil
	}
	var raw []byte
	var label string
	err := t.row(`SELECT e.confirmed_at,coalesce(e.label,''),u.proof,
 (SELECT CASE WHEN purpose='routine' AND verdict='correct' AND sent_at IS NOT NULL AND replay_of IS NULL
 THEN completed_at END FROM candy_probe_attempts
 WHERE plan_id=$1 AND revision=$2 AND evidence=$3 AND purpose<>'diagnostic' AND epoch=$5
 ORDER BY created_at DESC,id DESC LIMIT 1)
 FROM (SELECT 1) base LEFT JOIN candy_probe_events e ON e.plan_id=$1 AND e.revision=$2 AND e.id=$4 AND e.status='confirmed'
 LEFT JOIN candy_shadow_supply u ON u.plan_id=$1 AND u.revision=$2 AND u.evidence=$3`,
		p.ID, p.Revision, p.Evidence, p.State.Event, t.policy.Epoch).Scan(&proof.Confirmed, &label, &raw, &proof.Correct)
	if err != nil {
		return proof, err
	}
	if label == "false_positive" || label == "insufficient" {
		proof.Block = "review"
		return proof, nil
	}
	if raw == nil || route.Fingerprint == "" {
		if proof.Confirmed != nil || proof.Event == 0 && proof.Correct != nil {
			proof.Block = "supply"
			if raw != nil {
				proof.Block = "route"
			}
		}
		return proof, nil
	}
	if err = json.Unmarshal(raw, &proof.Supply); err != nil {
		return proof, err
	}
	pre, err := t.checkGrant(p.Account, p.Settings, route, "")
	if err != nil {
		return proof, err
	}
	if pre.Blocked != "" || pre.Evidence != p.Evidence ||
		route.CheckSnapshot == nil || !route.CheckSnapshot(t.ctx, t.Tx) {
		proof.Block = "route"
	} else {
		proof.ValidUntil = proof.Supply.Until
		if pre.Until != nil && pre.Until.Before(proof.ValidUntil) {
			proof.ValidUntil = *pre.Until
		}
		if pre.FeedUntil != nil && pre.FeedUntil.Before(proof.ValidUntil) {
			proof.ValidUntil = *pre.FeedUntil
		}
	}
	return proof, nil
}

func (s *Probes) flushShadow(ctx context.Context) {
	batch := make([]shadowDecision, 0, len(s.Shadow.queue))
	for range cap(batch) {
		attempt := <-s.Shadow.queue
		batch = append(batch, attempt.decide())
	}
	if len(batch) == 0 {
		return
	}
	raw, err := json.Marshal(batch)
	var written int64
	if err == nil {
		var result sql.Result
		result, err = s.db.ExecContext(ctx, `WITH active AS (`+shadowConfigs+`)
 INSERT INTO candy_shadow_decisions(account_id,revision,observed_at,plan_id,outcome,reason,detail)
 SELECT a.account_id,(d->'settings'->>'revision')::bigint,(d->>'at')::timestamptz,
 NULLIF((d->'source'->>'plan')::bigint,0),d->>'outcome',d->>'reason',d
 FROM jsonb_array_elements($1::jsonb) d JOIN active a ON a.account_id=(d->>'actual')::bigint
 AND a.enabled AND (a.settings->>'revision')::bigint=(d->'settings'->>'revision')::bigint`, string(raw))
		if err == nil {
			written, err = result.RowsAffected()
		}
	}
	if err != nil {
		log.Printf("candy shadow write failed (%T)", err)
	}
	s.Shadow.dropped.Add(uint64(int64(len(batch)) - written))
}

func (s *Probes) runShadow(ctx context.Context) {
	s.Shadow.queue = make(chan *ShadowAttempt, 256)
	refresh := time.NewTicker(5 * time.Second)
	flush := time.NewTicker(time.Second)
	cleanup := time.NewTicker(30 * time.Second)
	defer refresh.Stop()
	defer flush.Stop()
	defer cleanup.Stop()
	for {
		select {
		case <-ctx.Done():
			s.Shadow.current.Store(nil)
			end, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			s.flushShadow(end)
			cancel()
			return
		case <-refresh.C:
			deadline, cancel := context.WithTimeout(ctx, 4*time.Second)
			err := s.refreshShadow(deadline)
			cancel()
			if err != nil {
				s.Shadow.current.Store(nil)
				if ctx.Err() == nil {
					log.Printf("candy shadow refresh failed (%T)", err)
				}
			}
		case <-flush.C:
			deadline, cancel := context.WithTimeout(ctx, 2*time.Second)
			s.flushShadow(deadline)
			cancel()
		case <-cleanup.C:
			deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, err := s.db.ExecContext(deadline, `DELETE FROM candy_shadow_decisions WHERE id IN
   (SELECT id FROM candy_shadow_decisions WHERE observed_at<now()-interval '30 days' ORDER BY observed_at LIMIT 10000 FOR UPDATE SKIP LOCKED)`)
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Printf("candy shadow retention failed (%T)", err)
			}
		}
	}
}
