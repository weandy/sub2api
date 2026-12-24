package candy

import "context"

// A correction is another trusted receipt, never an admin-supplied amount.
// It must identify the affected attempt and agree with its network evidence.
func (t *probeTx) resolveReceipt(incident, replacement int64) error {
	if t.policy.Frozen == "" {
		return ErrConflict
	}
	var id, amount, held int64
	var old *int64
	var day, issuer, subject, ref, purpose string
	err := t.row(`SELECT a.id,a.actual,a.reserved,a.day::text,a.issuer,a.subject_ref,a.purpose,b.micros,b.bill_ref
 FROM candy_probe_receipts issue JOIN candy_probe_attempts a USING(correlation)
 JOIN candy_probe_receipts b ON b.correlation=a.correlation
 WHERE a.currency='CNY' AND issue.id=$1 AND b.id=$2 AND issue.disposition IN ('bill_conflict','overrun') AND issue.resolved_by IS NULL
 AND a.completed_at IS NOT NULL AND a.sent_at IS NOT NULL AND (b.no_charge OR a.upstream_hash IS NULL OR a.upstream_hash=b.upstream_hash)
 AND NOT EXISTS(SELECT 1 FROM candy_probe_receipts pending WHERE pending.correlation=a.correlation AND pending.disposition='' AND pending.id<>b.id)
 FOR UPDATE OF a,issue,b`, incident, replacement).Scan(&id, &old, &held, &day, &issuer, &subject, &purpose, &amount, &ref)
	if err != nil {
		return err
	}
	digest := hash(issuer + "\x00" + subject + "\x00" + ref)
	conflict, err := t.receiptTaken(replacement)
	if err != nil {
		return err
	}
	if conflict {
		return ErrConflict
	}
	delta := amount
	if old != nil {
		held = 0
		delta -= *old
	}
	if err = t.exec(`UPDATE candy_probe_days SET settled=settled+$2,pending=pending-$3,
 routine_settled=routine_settled+CASE WHEN $4 THEN $2 ELSE 0 END,
 routine_pending=routine_pending-CASE WHEN $4 THEN $3 ELSE 0 END WHERE day=$1`, day, delta, held, purpose != "confirmation"); err != nil {
		return err
	}
	if err = t.exec(`UPDATE candy_probe_attempts SET actual=$2,settled_at=$3,bill_hash=$4,receipt_id=$5,
 upstream_hash=coalesce(upstream_hash,(SELECT upstream_hash FROM candy_probe_receipts WHERE id=$5 AND NOT no_charge)) WHERE id=$1`, id, amount, t.now, digest, replacement); err != nil {
		return err
	}
	if err = t.exec("UPDATE candy_probe_receipts SET disposition='correction' WHERE id=$1", replacement); err != nil {
		return err
	}
	if err = t.exec("UPDATE candy_probe_receipts SET resolved_by=$2 WHERE id=$1", incident, replacement); err != nil {
		return err
	}
	return t.exec("UPDATE candy_budget SET revision=revision+1 WHERE singleton")
}

// Require retirement of every disputed binding before admitting a new calibration.
const canUnfreeze = `NOT EXISTS(SELECT 1 FROM candy_probe_attempts WHERE completed_at IS NULL OR (intent_at IS NOT NULL AND actual IS NULL))
 AND NOT EXISTS(SELECT 1 FROM candy_probe_receipts WHERE disposition='' OR (disposition IN ('bill_conflict','overrun') AND resolved_by IS NULL))
 AND NOT EXISTS(SELECT 1 FROM candy_probe_receipts b JOIN candy_probe_attempts a USING(correlation)
 JOIN candy_probe_grants g ON g.binding=a.settings->>'binding' AND g.account_id=a.account_id
 WHERE b.disposition IN ('bill_conflict','overrun') AND NOT g.revoked)
 AND NOT EXISTS(SELECT 1 FROM candy_probe_days WHERE pending<>0 OR routine_pending<>0 OR usd_pending<>0 OR usd_routine_pending<>0)`

func (s *Probes) Unfreeze(ctx context.Context, actor, revision int64) error {
	if actor <= 0 || revision <= 0 {
		return ErrInvalid
	}
	return s.write(ctx, func(t *probeTx) error {
		if t.policy.Frozen == "" || t.policy.Revision != revision || t.policy.Enabled || t.policy.Manual || t.policy.Auto {
			return ErrConflict
		}
		var ready bool
		if err := t.row("SELECT " + canUnfreeze).Scan(&ready); err != nil {
			return err
		}
		if !ready {
			return ErrConflict
		}
		if err := t.exec(`INSERT INTO candy_probe_unfreezes(revision,actor_id,reason,reviewed_at) VALUES($1,$2,$3,$4)`, revision, actor, t.policy.Frozen, t.now); err != nil {
			return err
		}
		return t.exec(`UPDATE candy_budget SET probe_frozen='',revision=revision+1,probe_epoch=probe_epoch+1 WHERE singleton`)
	})
}
