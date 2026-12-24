-- Offline evidence only. No gateway, billing or scheduler tables are touched.
CREATE TABLE IF NOT EXISTS candy_budget (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    revision BIGINT NOT NULL DEFAULT 1,
    daily_micros BIGINT NOT NULL CHECK (daily_micros BETWEEN 0 AND 10000000),
    routine_micros BIGINT NOT NULL CHECK (routine_micros BETWEEN 0 AND daily_micros)
);
INSERT INTO candy_budget (daily_micros, routine_micros)
VALUES (10000000, 7000000) ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS candy_rules (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL,
    model VARCHAR(128) NOT NULL,
    revision BIGINT NOT NULL DEFAULT 1,
    target JSONB NOT NULL,
    settings JSONB NOT NULL,
    state JSONB NOT NULL DEFAULT '{}',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, model)
);

CREATE TABLE IF NOT EXISTS candy_observations (
    id BIGSERIAL PRIMARY KEY,
    rule_id BIGINT NOT NULL REFERENCES candy_rules(id),
    revision BIGINT NOT NULL,
    sample_digest BYTEA NOT NULL UNIQUE,
    observed_at TIMESTAMPTZ NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    purpose TEXT NOT NULL CHECK (purpose IN ('diagnostic','routine','confirmation')),
    verdict TEXT NOT NULL CHECK (verdict IN ('correct','wrong','unknown','availability')),
    confirmed BOOLEAN NOT NULL,
    result JSONB NOT NULL
);
CREATE INDEX IF NOT EXISTS candy_history_idx ON candy_observations (rule_id, observed_at DESC, id DESC);
