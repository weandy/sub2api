-- Paid observations start disabled and have their own immutable attempt history.
ALTER TABLE candy_budget
    ADD COLUMN IF NOT EXISTS probe_enabled boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS probe_auto boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS probe_manual boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS probe_epoch bigint NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS probe_concurrency int NOT NULL DEFAULT 1 CHECK (probe_concurrency BETWEEN 1 AND 3),
    ADD COLUMN IF NOT EXISTS probe_pending_hours int NOT NULL DEFAULT 24 CHECK (probe_pending_hours BETWEEN 1 AND 168),
    ADD COLUMN IF NOT EXISTS probe_frozen text NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS candy_probe_plans (
    id bigserial PRIMARY KEY,
    revision bigint NOT NULL DEFAULT 1,
    account_id bigint NOT NULL CHECK (account_id > 0),
    settings jsonb NOT NULL,
    evidence text NOT NULL,
    enabled boolean NOT NULL DEFAULT false,
    archived boolean NOT NULL DEFAULT false,
    next_at timestamptz,
    state jsonb NOT NULL DEFAULT '{}',
    blocked text NOT NULL DEFAULT '',
    actor_id bigint NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS candy_probe_scope ON candy_probe_plans
    (account_id,(settings->>'group'),(settings->>'model'),(settings->>'protocol'),(settings->>'effort')) WHERE NOT archived;
CREATE INDEX IF NOT EXISTS candy_probe_due ON candy_probe_plans(next_at) WHERE enabled;

CREATE TABLE IF NOT EXISTS candy_probe_events (
    id bigserial PRIMARY KEY,
    plan_id bigint NOT NULL REFERENCES candy_probe_plans(id),
    revision bigint NOT NULL,
    first_at timestamptz NOT NULL,
    deadline timestamptz NOT NULL,
    confirmed_at timestamptz,
    passed_at timestamptz,
    status text NOT NULL CHECK (status IN ('open','confirmed','closed','passed')),
    reason text NOT NULL DEFAULT '',
    label text NOT NULL DEFAULT 'pending',
    review_version bigint NOT NULL DEFAULT 1,
    review_actor bigint,
    reviewed_at timestamptz
);
CREATE UNIQUE INDEX IF NOT EXISTS candy_probe_current_event ON candy_probe_events(plan_id) WHERE status IN ('open','confirmed');

CREATE TABLE IF NOT EXISTS candy_probe_days (
    day date PRIMARY KEY,
    settled bigint NOT NULL DEFAULT 0 CHECK (settled >= 0),
    pending bigint NOT NULL DEFAULT 0 CHECK (pending >= 0),
    routine_settled bigint NOT NULL DEFAULT 0 CHECK (routine_settled BETWEEN 0 AND settled),
    routine_pending bigint NOT NULL DEFAULT 0 CHECK (routine_pending BETWEEN 0 AND pending)
);

CREATE TABLE IF NOT EXISTS candy_probe_attempts (
    id bigserial PRIMARY KEY,
    plan_id bigint NOT NULL REFERENCES candy_probe_plans(id),
    revision bigint NOT NULL,
    epoch bigint NOT NULL,
    slot text UNIQUE NOT NULL,
    account_id bigint NOT NULL,
    correlation text UNIQUE NOT NULL,
    issuer text,
    subject_ref text,
    upstream_hash text,
    receipt_id bigint UNIQUE,
    settings jsonb NOT NULL,
    evidence text NOT NULL,
    purpose text NOT NULL CHECK (purpose IN ('routine','confirmation','diagnostic')),
    step int NOT NULL CHECK (step BETWEEN 0 AND 3),
    event_id bigint REFERENCES candy_probe_events(id),
    actor_id bigint,
    created_at timestamptz NOT NULL,
    intent_at timestamptz,
    sent_at timestamptz,
    expires_at timestamptz NOT NULL,
    completed_at timestamptz,
    verdict text NOT NULL DEFAULT 'queued',
    reason text NOT NULL DEFAULT '',
    transport_reason text NOT NULL DEFAULT '',
    cooldown_until timestamptz,
    answer text NOT NULL DEFAULT '',
    response_hash text UNIQUE,
    replay_of bigint REFERENCES candy_probe_attempts(id),
    day date REFERENCES candy_probe_days(day),
    reserved bigint NOT NULL DEFAULT 0 CHECK (reserved >= 0),
    actual bigint CHECK (actual >= 0),
    budget_revision bigint,
    bill_hash text UNIQUE,
    settled_at timestamptz,
    CHECK ((intent_at IS NULL AND day IS NULL AND reserved=0) OR (intent_at IS NOT NULL AND day IS NOT NULL AND reserved>0))
);
CREATE UNIQUE INDEX IF NOT EXISTS candy_probe_active ON candy_probe_attempts(plan_id) WHERE completed_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS candy_probe_inflight ON candy_probe_attempts(account_id) WHERE intent_at IS NOT NULL AND completed_at IS NULL;
CREATE INDEX IF NOT EXISTS candy_probe_history ON candy_probe_attempts(plan_id,created_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS candy_probe_pending ON candy_probe_attempts(intent_at) WHERE intent_at IS NOT NULL AND actual IS NULL;
CREATE INDEX IF NOT EXISTS candy_probe_event ON candy_probe_attempts(event_id) WHERE event_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS candy_probe_cooldown ON candy_probe_attempts(account_id,cooldown_until) WHERE cooldown_until IS NOT NULL;

-- Independent provider integration owns these inputs. No admin write endpoints.
-- A grant certifies a hard CNY cap, request correlation and a dedicated billing
-- identity for this exact route. Empty or stale feeds deny new dispatches.
CREATE TABLE IF NOT EXISTS candy_probe_grants (
    binding text PRIMARY KEY,
    account_id bigint NOT NULL,
    route_hash text NOT NULL,
    issuer text NOT NULL,
    subject_ref text NOT NULL,
    price_version text NOT NULL,
    cap_micros bigint NOT NULL CHECK (cap_micros BETWEEN 1 AND 10000000),
    valid_until timestamptz NOT NULL,
    feed_until timestamptz NOT NULL,
    revoked boolean NOT NULL DEFAULT false,
    verified_account_at timestamptz
);
CREATE INDEX IF NOT EXISTS candy_probe_grant_account ON candy_probe_grants(account_id);

-- Append-only input. Replay and conflicting revisions must both be observable.
CREATE TABLE IF NOT EXISTS candy_probe_receipts (
    id bigserial PRIMARY KEY,
    issuer text NOT NULL,
    subject_ref text NOT NULL,
    correlation text NOT NULL,
    upstream_hash text NOT NULL CHECK (upstream_hash ~ '^[a-f0-9]{64}$'),
    bill_ref text NOT NULL,
    purpose text NOT NULL,
    currency text NOT NULL,
    micros bigint NOT NULL CHECK (micros >= 0),
    sent_day date NOT NULL,
    disposition text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS candy_probe_unprocessed ON candy_probe_receipts(id) WHERE disposition='';
CREATE INDEX IF NOT EXISTS candy_probe_upstream ON candy_probe_attempts(upstream_hash) WHERE upstream_hash IS NOT NULL;
