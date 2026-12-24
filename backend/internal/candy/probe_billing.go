package candy

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Maintenance is independent of dispatch flags. No inferred amount, including
// zero, can release a reservation for an uncertain delivery.
func (s *Probes) maintain(ctx context.Context) error {
	var pending bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM candy_probe_attempts WHERE completed_at IS NULL AND expires_at<now())
 OR EXISTS(SELECT 1 FROM candy_probe_receipts WHERE disposition='')`).Scan(&pending)
	if err != nil || !pending {
		return err
	}
	return s.write(ctx, func(t *probeTx) error {
		var d probeJob
		var sent *time.Time
		err := t.row(`SELECT id,plan_id,purpose,sent_at FROM candy_probe_attempts WHERE completed_at IS NULL AND expires_at<$1 ORDER BY id LIMIT 1`, t.now).Scan(&d.ID, &d.PlanID, &d.Purpose, &sent)
		if err == nil {
			p, err := t.plan(d.PlanID)
			if err != nil {
				return err
			}
			r := ProbeResult{Verdict: "skipped", Reason: "expired"}
			if sent != nil {
				d.Sent = *sent
				r = ProbeResult{Verdict: "unknown", Reason: "dispatch_uncertain"}
			}
			if err = t.complete(p, d, r, ""); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return t.settleReceipt()
	})
}

func (t *probeTx) settleReceipt() error {
	// Legacy direct imports may predate scoped ingestion. Quarantine
	// receipts without a dispatch permit so they cannot stall the runner.
	if err := t.exec(`UPDATE candy_probe_receipts b SET disposition='unmatched' WHERE disposition=''
 AND NOT EXISTS(SELECT 1 FROM candy_probe_attempts a WHERE a.correlation=b.correlation AND a.currency='CNY' AND a.intent_at IS NOT NULL)`); err != nil {
		return err
	}
	var receipt, id, amount, held int64
	var issuer, subject, ref, day, purpose string
	var matches bool
	var actual *int64
	var previous *string
	err := t.row(`SELECT b.id,a.id,b.micros,a.reserved,a.issuer,a.subject_ref,b.bill_ref,a.day::text,a.purpose,
 coalesce(b.issuer=a.issuer AND b.subject_ref=a.subject_ref AND b.currency='CNY' AND b.purpose=a.purpose
 AND b.sent_day=a.day AND (b.no_charge OR a.upstream_hash IS NULL OR b.upstream_hash=a.upstream_hash),false),a.actual,a.bill_hash
 FROM candy_probe_receipts b JOIN candy_probe_attempts a ON a.correlation=b.correlation
 WHERE b.disposition='' AND a.currency='CNY' AND a.intent_at IS NOT NULL AND a.completed_at IS NOT NULL
 ORDER BY b.id LIMIT 1 FOR UPDATE OF a,b`).Scan(&receipt, &id, &amount, &held, &issuer, &subject, &ref, &day, &purpose, &matches, &actual, &previous)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	mark := func(status string) error {
		return t.exec("UPDATE candy_probe_receipts SET disposition=$2 WHERE id=$1", receipt, status)
	}
	freeze := func(reason string) error {
		if err := mark(reason); err != nil {
			return err
		}
		if err := t.stop(reason); err != nil {
			return err
		}
		if err := t.exec("UPDATE candy_probe_plans SET evidence='' WHERE NOT archived"); err != nil {
			return err
		}
		return t.exec(`UPDATE candy_budget SET probe_frozen=$1,probe_calibration_after=clock_timestamp(),probe_enabled=false,probe_auto=false,probe_manual=false,
 revision=revision+1,probe_epoch=probe_epoch+1 WHERE singleton`, reason)
	}
	if !matches || !identifier.MatchString(ref) || amount > maxReceiptMicros {
		return freeze("bill_conflict")
	}
	digest := hash(issuer + "\x00" + subject + "\x00" + ref)
	if actual != nil {
		if previous != nil && *actual == amount && *previous == digest {
			return mark("duplicate")
		}
		return freeze("bill_conflict")
	}
	exists, err := t.receiptTaken(receipt)
	if err != nil {
		return err
	}
	if exists {
		return freeze("bill_conflict")
	}
	var routine, ordinary int64
	if purpose != "confirmation" {
		routine, ordinary = amount, held
	}
	if err = t.exec(`UPDATE candy_probe_days SET settled=settled+$2,pending=pending-$3,routine_settled=routine_settled+$4,
 routine_pending=routine_pending-$5 WHERE day=$1`, day, amount, held, routine, ordinary); err != nil {
		return err
	}
	if err = t.exec(`UPDATE candy_probe_attempts SET actual=$2,settled_at=$3,bill_hash=$4,receipt_id=$5,upstream_hash=coalesce(upstream_hash,(SELECT upstream_hash FROM candy_probe_receipts WHERE id=$5 AND NOT no_charge)) WHERE id=$1`, id, amount, t.now, digest, receipt); err != nil {
		return err
	}
	if amount > held {
		return freeze("overrun")
	}
	return mark("settled")
}

// A corrected bill still belongs to its original request. A zero-charge
// certificate consumes its own bill reference but no upstream request ID.
func (t *probeTx) receiptTaken(receipt int64) (bool, error) {
	var taken bool
	err := t.row(`SELECT EXISTS(SELECT 1 FROM candy_probe_receipts b JOIN candy_probe_receipts prior
 ON prior.issuer=b.issuer AND prior.subject_ref=b.subject_ref AND prior.correlation<>b.correlation
 AND (prior.bill_ref=b.bill_ref OR (NOT b.no_charge AND NOT prior.no_charge AND prior.upstream_hash=b.upstream_hash))
 WHERE b.id=$1 AND prior.disposition IN ('settled','overrun','correction'))`, receipt).Scan(&taken)
	return taken, err
}
