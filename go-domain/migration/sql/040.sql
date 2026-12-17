-- Story follow pushes. Additive: old images never insert kind 'story' and always set edition fields.
ALTER TABLE __SCHEMA_Q__.push_installations ADD COLUMN IF NOT EXISTS digest BOOLEAN NOT NULL DEFAULT true;
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.push_story_follows (
 installation_id UUID NOT NULL REFERENCES __SCHEMA_Q__.push_installations(installation_id) ON DELETE CASCADE,
 key BIGINT NOT NULL CONSTRAINT push_story_follows_key_check CHECK (key > 0),
 revision TEXT REFERENCES __SCHEMA_Q__.story_editions(revision) ON DELETE SET NULL,
 seq BIGINT NOT NULL DEFAULT 0 CONSTRAINT push_story_follows_seq_check CHECK (seq >= 0),
 notified_at TIMESTAMPTZ,
 last_activity_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 CONSTRAINT push_story_follows_pkey PRIMARY KEY (installation_id, key)
);
CREATE INDEX IF NOT EXISTS idx_push_story_follows_key ON __SCHEMA_Q__.push_story_follows(key);
CREATE INDEX IF NOT EXISTS idx_push_story_follows_notified ON __SCHEMA_Q__.push_story_follows(notified_at NULLS FIRST);
CREATE INDEX IF NOT EXISTS idx_push_story_follows_activity ON __SCHEMA_Q__.push_story_follows(last_activity_at);
REVOKE ALL ON __SCHEMA_Q__.push_story_follows FROM PUBLIC;
DO $deliveries$
DECLARE c record;
BEGIN
 -- The kind check from 021 is auto-named; find it by definition rather than by name.
 FOR c IN SELECT conname FROM pg_catalog.pg_constraint
  WHERE conrelid = to_regclass(format('%I.push_deliveries', __SCHEMA_LITERAL__)) AND contype = 'c'
  AND pg_get_constraintdef(oid) ~ '^CHECK \(\(?kind = ANY' LOOP
  EXECUTE format('ALTER TABLE __SCHEMA_Q__.push_deliveries DROP CONSTRAINT %I', c.conname);
 END LOOP;
END
$deliveries$;
ALTER TABLE __SCHEMA_Q__.push_deliveries DROP CONSTRAINT IF EXISTS push_deliveries_kind_check;
ALTER TABLE __SCHEMA_Q__.push_deliveries ADD CONSTRAINT push_deliveries_kind_check CHECK (kind IN ('challenge','digest','canary','story'));
ALTER TABLE __SCHEMA_Q__.push_deliveries ALTER COLUMN edition_id DROP NOT NULL;
ALTER TABLE __SCHEMA_Q__.push_deliveries ALTER COLUMN edition_date DROP NOT NULL;
ALTER TABLE __SCHEMA_Q__.push_deliveries DROP CONSTRAINT IF EXISTS push_deliveries_edition_by_kind_check;
ALTER TABLE __SCHEMA_Q__.push_deliveries ADD CONSTRAINT push_deliveries_edition_by_kind_check CHECK (kind NOT IN ('digest','canary') OR (edition_id IS NOT NULL AND edition_date IS NOT NULL));
ALTER TABLE __SCHEMA_Q__.push_deliveries ADD COLUMN IF NOT EXISTS story_key BIGINT;
ALTER TABLE __SCHEMA_Q__.push_deliveries ADD COLUMN IF NOT EXISTS story_count INTEGER;
ALTER TABLE __SCHEMA_Q__.push_deliveries DROP CONSTRAINT IF EXISTS push_deliveries_story_fields_check;
ALTER TABLE __SCHEMA_Q__.push_deliveries ADD CONSTRAINT push_deliveries_story_fields_check CHECK (kind <> 'story' OR (story_key IS NOT NULL AND story_count IS NOT NULL AND story_key > 0 AND story_count > 0));
CREATE INDEX IF NOT EXISTS idx_push_deliveries_story_cap ON __SCHEMA_Q__.push_deliveries(installation_id, created_at) WHERE kind='story';
ALTER TABLE __SCHEMA_Q__.push_cutover ADD COLUMN IF NOT EXISTS story_enabled BOOLEAN NOT NULL DEFAULT false;
DO $grants$
BEGIN
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_domain_runtime') THEN
 GRANT SELECT, INSERT, UPDATE, DELETE ON __SCHEMA_Q__.push_story_follows TO news_domain_runtime;
 END IF;
END
$grants$;
