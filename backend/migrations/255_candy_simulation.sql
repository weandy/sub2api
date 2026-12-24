-- Synthetic plans have their own evidence and ledger. Only the limits are shared.
ALTER TABLE candy_budget
    ADD COLUMN IF NOT EXISTS sim_enabled boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS sim_auto boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS sim_manual boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS sim_epoch bigint NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS sim_concurrency int NOT NULL DEFAULT 1 CHECK (sim_concurrency BETWEEN 1 AND 3),
    ADD COLUMN IF NOT EXISTS sim_pending_hours int NOT NULL DEFAULT 24 CHECK (sim_pending_hours BETWEEN 1 AND 168),
    ADD COLUMN IF NOT EXISTS sim_frozen text NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS candy_sim_plans (
    id bigserial PRIMARY KEY,
    revision bigint NOT NULL DEFAULT 1,
    fixture text NOT NULL CHECK (fixture IN ('oauth','api-a','api-b')),
    settings jsonb NOT NULL,
    evidence text NOT NULL,
    enabled boolean NOT NULL DEFAULT false,
    archived boolean NOT NULL DEFAULT false,
    next_at timestamptz,
    state jsonb NOT NULL DEFAULT '{}',
    blocked text NOT NULL DEFAULT '',
    actor_id bigint NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS candy_sim_scope ON candy_sim_plans
    (fixture,(settings->>'group'),(settings->>'model'),(settings->>'protocol'),(settings->>'effort')) WHERE NOT archived;
CREATE INDEX IF NOT EXISTS candy_sim_due ON candy_sim_plans(next_at) WHERE enabled;

CREATE TABLE IF NOT EXISTS candy_sim_events (
    id bigserial PRIMARY KEY,
    plan_id bigint NOT NULL REFERENCES candy_sim_plans(id),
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
CREATE UNIQUE INDEX IF NOT EXISTS candy_sim_current_event ON candy_sim_events(plan_id) WHERE status IN ('open','confirmed');

CREATE TABLE IF NOT EXISTS candy_sim_days (
    day date PRIMARY KEY,
    settled bigint NOT NULL DEFAULT 0 CHECK (settled >= 0),
    pending bigint NOT NULL DEFAULT 0 CHECK (pending >= 0),
    routine_settled bigint NOT NULL DEFAULT 0 CHECK (routine_settled BETWEEN 0 AND settled),
    routine_pending bigint NOT NULL DEFAULT 0 CHECK (routine_pending BETWEEN 0 AND pending)
);

CREATE TABLE IF NOT EXISTS candy_sim_attempts (
    id bigserial PRIMARY KEY,
    plan_id bigint NOT NULL REFERENCES candy_sim_plans(id),
    revision bigint NOT NULL,
    epoch bigint NOT NULL,
    slot text UNIQUE NOT NULL,
    fixture text NOT NULL,
    settings jsonb NOT NULL,
    evidence text NOT NULL,
    purpose text NOT NULL CHECK (purpose IN ('routine','confirmation','diagnostic')),
    step int NOT NULL CHECK (step BETWEEN 0 AND 3),
    event_id bigint REFERENCES candy_sim_events(id),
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
    replay_of bigint REFERENCES candy_sim_attempts(id),
    day date REFERENCES candy_sim_days(day),
    reserved bigint NOT NULL DEFAULT 0 CHECK (reserved >= 0),
    actual bigint CHECK (actual >= 0),
    budget_revision bigint,
    bill_hash text UNIQUE,
    settled_at timestamptz,
    CHECK ((intent_at IS NULL AND day IS NULL AND reserved=0) OR (intent_at IS NOT NULL AND day IS NOT NULL AND reserved>0))
);
CREATE UNIQUE INDEX IF NOT EXISTS candy_sim_active ON candy_sim_attempts(plan_id) WHERE completed_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS candy_sim_inflight ON candy_sim_attempts(fixture) WHERE intent_at IS NOT NULL AND completed_at IS NULL;
CREATE INDEX IF NOT EXISTS candy_sim_history ON candy_sim_attempts(plan_id,created_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS candy_sim_pending ON candy_sim_attempts(intent_at) WHERE intent_at IS NOT NULL AND actual IS NULL;
CREATE INDEX IF NOT EXISTS candy_sim_event ON candy_sim_attempts(event_id) WHERE event_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS candy_sim_cooldown ON candy_sim_attempts(fixture,cooldown_until) WHERE cooldown_until IS NOT NULL;
