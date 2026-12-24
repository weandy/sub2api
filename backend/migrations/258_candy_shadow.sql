-- Append-only settings per source account. Revision zero means disabled.
CREATE TABLE IF NOT EXISTS candy_shadow_settings (
    account_id bigint NOT NULL,
    revision bigint NOT NULL,
    enabled boolean NOT NULL,
    settings jsonb NOT NULL,
    actor_id bigint NOT NULL,
    changed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (account_id,revision)
);

CREATE TABLE IF NOT EXISTS candy_shadow_supply (
    plan_id bigint PRIMARY KEY REFERENCES candy_probe_plans(id),
    revision bigint NOT NULL,
    evidence text NOT NULL,
    version bigint NOT NULL,
    measured_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    proof jsonb NOT NULL
);

CREATE TABLE IF NOT EXISTS candy_shadow_decisions (
    id bigserial PRIMARY KEY,
    account_id bigint NOT NULL,
    revision bigint NOT NULL,
    observed_at timestamptz NOT NULL,
    plan_id bigint REFERENCES candy_probe_plans(id),
    outcome text NOT NULL CHECK (outcome IN ('keep','switch','unknown')),
    reason text NOT NULL,
    detail jsonb NOT NULL,
    FOREIGN KEY (account_id,revision) REFERENCES candy_shadow_settings(account_id,revision)
);
CREATE INDEX IF NOT EXISTS candy_shadow_history ON candy_shadow_decisions(account_id,observed_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS candy_shadow_expiry ON candy_shadow_decisions(observed_at);
