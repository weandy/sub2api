-- Input is scoped to a trusted local billing process, never to the admin API.
ALTER TABLE candy_probe_grants ADD COLUMN IF NOT EXISTS source_revision bigint NOT NULL DEFAULT 0;
ALTER TABLE candy_probe_receipts
    ADD COLUMN IF NOT EXISTS received_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN IF NOT EXISTS no_charge boolean NOT NULL DEFAULT false CHECK (NOT no_charge OR micros=0),
    ADD COLUMN IF NOT EXISTS resolved_by bigint REFERENCES candy_probe_receipts(id);
ALTER TABLE candy_budget ADD COLUMN IF NOT EXISTS probe_calibration_after timestamptz;

CREATE TABLE IF NOT EXISTS candy_probe_feed_log (
    issuer text NOT NULL,
    subject_ref text NOT NULL,
    account_id bigint NOT NULL,
    event_ref text NOT NULL,
    kind text NOT NULL,
    digest text NOT NULL,
    binding text,
    receipt_id bigint REFERENCES candy_probe_receipts(id),
    received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (issuer, subject_ref, account_id, event_ref)
);
CREATE TABLE IF NOT EXISTS candy_probe_unfreezes (
    revision bigint PRIMARY KEY,
    actor_id bigint NOT NULL,
    reason text NOT NULL,
    reviewed_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS candy_probe_incidents ON candy_probe_receipts(id)
    WHERE disposition IN ('overrun','bill_conflict') AND resolved_by IS NULL;
CREATE INDEX IF NOT EXISTS candy_probe_bill_history ON candy_probe_receipts(issuer,subject_ref,bill_ref);
CREATE INDEX IF NOT EXISTS candy_probe_revocations ON candy_probe_feed_log(binding) WHERE kind='revoke';
