-- Serialize with push lifecycle writes. Fanout can read cutover before the
-- advisory lock, so never wait for a conflicting table lock while holding it.
SELECT pg_advisory_xact_lock(1649258121,728442);
LOCK TABLE __SCHEMA_Q__.push_cutover, __SCHEMA_Q__.push_readiness_events,
 __SCHEMA_Q__.push_challenges, __SCHEMA_Q__.push_installations,
 __SCHEMA_Q__.push_deliveries, __SCHEMA_Q__.integration_credentials
 IN ACCESS EXCLUSIVE MODE NOWAIT;

ALTER TABLE __SCHEMA_Q__.integration_credentials DROP CONSTRAINT IF EXISTS integration_credentials_provider_check;
ALTER TABLE __SCHEMA_Q__.integration_credentials ADD CONSTRAINT integration_credentials_provider_check
 CHECK (provider IN ('gemini','openai','telegram','viber','apns','jev','fcm'));

ALTER TABLE __SCHEMA_Q__.push_cutover ADD COLUMN IF NOT EXISTS fcm_enabled BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE __SCHEMA_Q__.push_installations ADD COLUMN IF NOT EXISTS provider TEXT NOT NULL DEFAULT 'apns' CHECK (provider IN ('apns','fcm'));
ALTER TABLE __SCHEMA_Q__.push_installations DROP CONSTRAINT IF EXISTS push_installations_fcm_environment_check;
ALTER TABLE __SCHEMA_Q__.push_installations ADD CONSTRAINT push_installations_fcm_environment_check
 CHECK (provider <> 'fcm' OR environment = 'production');
ALTER TABLE __SCHEMA_Q__.push_deliveries ADD COLUMN IF NOT EXISTS provider TEXT NOT NULL DEFAULT 'apns' CHECK (provider IN ('apns','fcm'));
ALTER TABLE __SCHEMA_Q__.push_deliveries DROP CONSTRAINT IF EXISTS push_deliveries_fcm_environment_check;
ALTER TABLE __SCHEMA_Q__.push_deliveries ADD CONSTRAINT push_deliveries_fcm_environment_check
 CHECK (provider <> 'fcm' OR environment = 'production');
ALTER TABLE __SCHEMA_Q__.push_challenges ADD COLUMN IF NOT EXISTS provider TEXT NOT NULL DEFAULT 'apns' CHECK (provider IN ('apns','fcm'));
ALTER TABLE __SCHEMA_Q__.push_challenges DROP CONSTRAINT IF EXISTS push_challenges_fcm_environment_check;
ALTER TABLE __SCHEMA_Q__.push_challenges ADD CONSTRAINT push_challenges_fcm_environment_check
 CHECK (provider <> 'fcm' OR environment = 'production');

-- Independent progress through the same immutable events, including while one sender is down.
ALTER TABLE __SCHEMA_Q__.push_readiness_events ADD COLUMN IF NOT EXISTS fcm_fanout_cursor UUID;
ALTER TABLE __SCHEMA_Q__.push_readiness_events ADD COLUMN IF NOT EXISTS fcm_fanout_completed_at TIMESTAMPTZ;
DROP INDEX IF EXISTS __SCHEMA_Q__.uq_push_digest_token_day_locale;
CREATE UNIQUE INDEX IF NOT EXISTS uq_push_digest_provider_token_day_locale
 ON __SCHEMA_Q__.push_deliveries(provider,token_hash,environment,edition_date,locale) WHERE kind='digest';
CREATE INDEX IF NOT EXISTS idx_push_deliveries_provider_due
 ON __SCHEMA_Q__.push_deliveries(provider,next_attempt_at,created_at) WHERE state IN ('pending','retry_wait');
CREATE INDEX IF NOT EXISTS idx_push_challenges_provider_due
 ON __SCHEMA_Q__.push_challenges(provider,next_attempt_at) WHERE state IN ('pending','retry_wait');
CREATE INDEX IF NOT EXISTS idx_push_story_token
 ON __SCHEMA_Q__.push_deliveries(provider,token_hash,environment,created_at) WHERE kind='story';
CREATE INDEX IF NOT EXISTS idx_push_active_token
 ON __SCHEMA_Q__.push_installations(provider,token_hash,environment) WHERE state='active';
CREATE INDEX IF NOT EXISTS idx_push_digest_fanout
 ON __SCHEMA_Q__.push_installations(provider,locale,installation_id) WHERE state='active' AND digest;
