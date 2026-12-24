-- Real probes use model USD, independent of the existing CNY simulation and receipts.
ALTER TABLE candy_budget
    ADD COLUMN IF NOT EXISTS probe_usd_daily bigint NOT NULL DEFAULT 10000000 CHECK (probe_usd_daily BETWEEN 0 AND 10000000),
    ADD COLUMN IF NOT EXISTS probe_usd_routine bigint NOT NULL DEFAULT 7000000 CHECK (probe_usd_routine BETWEEN 0 AND probe_usd_daily);

ALTER TABLE candy_probe_days
    ADD COLUMN IF NOT EXISTS usd_settled bigint NOT NULL DEFAULT 0 CHECK (usd_settled >= 0),
    ADD COLUMN IF NOT EXISTS usd_pending bigint NOT NULL DEFAULT 0 CHECK (usd_pending >= 0),
    ADD COLUMN IF NOT EXISTS usd_routine_settled bigint NOT NULL DEFAULT 0 CHECK (usd_routine_settled BETWEEN 0 AND usd_settled),
    ADD COLUMN IF NOT EXISTS usd_routine_pending bigint NOT NULL DEFAULT 0 CHECK (usd_routine_pending BETWEEN 0 AND usd_pending);

-- Rows predating this migration stay in CNY, including receipts still in flight.
ALTER TABLE candy_probe_attempts
    ADD COLUMN IF NOT EXISTS currency text NOT NULL DEFAULT 'CNY' CHECK (currency IN ('CNY','USD')),
    ADD COLUMN IF NOT EXISTS price_version text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS usage jsonb,
    ADD COLUMN IF NOT EXISTS account_micros bigint CHECK (account_micros >= 0),
    ADD COLUMN IF NOT EXISTS cost_status text NOT NULL DEFAULT '' CHECK (cost_status IN ('','usage','conservative','overrun','unsent'));

CREATE INDEX IF NOT EXISTS candy_probe_cost_day ON candy_probe_attempts(day) WHERE currency='USD' AND sent_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS candy_probe_cost_account ON candy_probe_attempts(account_id,created_at DESC);

-- Disable old schedules once. Re-arming needs an explicit identity, fresh quote and diagnostic.
UPDATE candy_budget SET probe_enabled=false,probe_auto=false,probe_manual=false,
    probe_epoch=probe_epoch+1, revision=revision+1
WHERE singleton AND (probe_enabled OR probe_auto OR probe_manual)
    AND NOT EXISTS (SELECT 1 FROM candy_probe_plans WHERE settings->>'identity' IN ('account','dedicated'));
UPDATE candy_probe_events SET status='closed',reason='revised'
WHERE status IN ('open','confirmed') AND plan_id IN (
    SELECT id FROM candy_probe_plans WHERE coalesce(settings->>'identity','')='');
UPDATE candy_probe_attempts SET completed_at=clock_timestamp(),verdict='skipped',reason='stopped'
WHERE currency='CNY' AND completed_at IS NULL AND intent_at IS NULL;
UPDATE candy_probe_plans SET enabled=false,next_at=NULL,evidence='',state='{}',blocked='paused',revision=revision+1
WHERE NOT archived AND coalesce(settings->>'identity','')='' AND (enabled OR evidence<>'' OR next_at IS NOT NULL OR state<>'{}');
