-- Permanent story keys survive edition rebuilds. Only keys that differ from story_id are stored;
-- the effective key of a story is coalesce(story_keys.key, story_id). Written by the operator only.
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_keys (
 revision text NOT NULL REFERENCES __SCHEMA_Q__.story_editions,
 story_id bigint NOT NULL,
 key bigint NOT NULL CHECK (key > 0),
 PRIMARY KEY (revision, story_id),
 UNIQUE (revision, key),
 FOREIGN KEY (revision, story_id) REFERENCES __SCHEMA_Q__.story_assignments(revision, article_id)
);
-- A retired key that leads to a live key in the given edition. Every edition carries its full alias set.
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_key_aliases (
 alias bigint NOT NULL CHECK (alias > 0),
 key bigint NOT NULL CHECK (key > 0),
 revision text NOT NULL REFERENCES __SCHEMA_Q__.story_editions,
 PRIMARY KEY (alias, revision),
 CHECK (alias <> key)
);
CREATE INDEX IF NOT EXISTS story_key_aliases_revision_key ON __SCHEMA_Q__.story_key_aliases(revision, key);
REVOKE ALL ON __SCHEMA_Q__.story_keys, __SCHEMA_Q__.story_key_aliases FROM PUBLIC;
-- Names move from (revision, story_id, locale) to (key, locale). Existing rows are from editions
-- without story_keys, so key = story_id.
DO $rekey$
BEGIN
 IF EXISTS (SELECT FROM information_schema.columns WHERE table_schema = __SCHEMA_LITERAL__ AND table_name = 'story_names' AND column_name = 'revision') THEN
 ALTER TABLE __SCHEMA_Q__.story_names ADD COLUMN IF NOT EXISTS key bigint;
 UPDATE __SCHEMA_Q__.story_names SET key = story_id;
 -- Defensive: several editions may have named the same story id; keep the newest name.
 DELETE FROM __SCHEMA_Q__.story_names a USING __SCHEMA_Q__.story_names b
 WHERE a.key = b.key AND a.locale = b.locale AND a.ctid <> b.ctid
 AND (a.named_at, a.revision) < (b.named_at, b.revision);
 -- Dropping the columns also drops the old primary key and the foreign key.
 ALTER TABLE __SCHEMA_Q__.story_names DROP COLUMN revision, DROP COLUMN story_id;
 ALTER TABLE __SCHEMA_Q__.story_names ALTER COLUMN key SET NOT NULL;
 ALTER TABLE __SCHEMA_Q__.story_names ADD CONSTRAINT story_names_key_check CHECK (key > 0);
 ALTER TABLE __SCHEMA_Q__.story_names ADD CONSTRAINT story_names_pkey PRIMARY KEY (key, locale);
 END IF;
END
$rekey$;
DO $keys$
BEGIN
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_web_runtime') THEN
 GRANT SELECT ON __SCHEMA_Q__.story_keys, __SCHEMA_Q__.story_key_aliases TO news_web_runtime;
 END IF;
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_domain_runtime') THEN
 GRANT SELECT ON __SCHEMA_Q__.story_keys, __SCHEMA_Q__.story_key_aliases TO news_domain_runtime;
 END IF;
END
$keys$;
