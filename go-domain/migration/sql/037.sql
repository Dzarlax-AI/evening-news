-- Operator-owned release switches. The ingestion worker can append but cannot publish.
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_editions (
 revision text PRIMARY KEY CHECK (revision ~ '^[a-zA-Z0-9_-]{1,64}$'),
 run_id bigint UNIQUE NOT NULL CHECK(run_id>0),
 source_run bigint NOT NULL REFERENCES __SCHEMA_Q__.story_library_runs(id),
 digest text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
 active boolean NOT NULL DEFAULT false, streaming boolean NOT NULL DEFAULT false,
 published boolean NOT NULL DEFAULT false, feedback boolean NOT NULL DEFAULT false,
 CHECK (NOT published OR active), CHECK(NOT feedback OR published)
);
CREATE UNIQUE INDEX IF NOT EXISTS story_one_active ON __SCHEMA_Q__.story_editions(active) WHERE active;
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_assignments (
 revision text NOT NULL REFERENCES __SCHEMA_Q__.story_editions,
 seq integer NOT NULL CHECK(seq>0),
 article_id bigint NOT NULL CHECK(article_id>0),
 story_id bigint NOT NULL, event_id bigint NOT NULL, reason text NOT NULL,
 ready_at timestamptz NOT NULL, approximate boolean NOT NULL,
 PRIMARY KEY(revision,article_id), UNIQUE(revision,seq),
 UNIQUE(revision,story_id,article_id),
 FOREIGN KEY(revision,story_id) REFERENCES __SCHEMA_Q__.story_assignments(revision,article_id),
 FOREIGN KEY(revision,story_id,event_id) REFERENCES __SCHEMA_Q__.story_assignments(revision,story_id,article_id)
);
CREATE INDEX IF NOT EXISTS story_members ON __SCHEMA_Q__.story_assignments(revision,story_id,seq);
CREATE INDEX IF NOT EXISTS story_activity ON __SCHEMA_Q__.story_assignments(revision,ready_at);
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_ratings (
 revision text NOT NULL, story_id bigint NOT NULL, article_id bigint NOT NULL CHECK(article_id>=0),
 event_id bigint, installation bytea NOT NULL CHECK(octet_length(installation)=32),
 platform text NOT NULL CHECK(platform IN ('ios','web')), client_version text NOT NULL,
 vote smallint NOT NULL CHECK(vote IN (-1,1)), reason text NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(revision,story_id,article_id,installation),
 FOREIGN KEY(revision,story_id) REFERENCES __SCHEMA_Q__.story_assignments(revision,article_id),
 FOREIGN KEY(revision,story_id,event_id) REFERENCES __SCHEMA_Q__.story_assignments(revision,story_id,article_id),
 CHECK ((article_id=0)=(event_id IS NULL))
);
CREATE INDEX IF NOT EXISTS story_rating_dates ON __SCHEMA_Q__.story_ratings(updated_at);
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_rating_history (
 day date NOT NULL, revision text NOT NULL, platform text NOT NULL, story_id bigint NOT NULL,
 article_id bigint NOT NULL, vote smallint NOT NULL, reason text NOT NULL, n bigint NOT NULL,
 PRIMARY KEY(day,revision,platform,story_id,article_id,vote,reason)
);
REVOKE ALL ON __SCHEMA_Q__.story_editions,__SCHEMA_Q__.story_assignments,__SCHEMA_Q__.story_ratings,__SCHEMA_Q__.story_rating_history FROM PUBLIC;
DO $roles$
BEGIN
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_web_runtime') THEN
 GRANT SELECT ON __SCHEMA_Q__.story_editions,__SCHEMA_Q__.story_assignments,__SCHEMA_Q__.story_rating_history TO news_web_runtime;
 GRANT SELECT,INSERT,UPDATE,DELETE ON __SCHEMA_Q__.story_ratings TO news_web_runtime;
 END IF;
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_domain_runtime') THEN
 GRANT SELECT ON __SCHEMA_Q__.story_editions TO news_domain_runtime;
 GRANT SELECT,INSERT ON __SCHEMA_Q__.story_assignments TO news_domain_runtime;
 GRANT SELECT,DELETE ON __SCHEMA_Q__.story_ratings TO news_domain_runtime;
 GRANT SELECT,INSERT,UPDATE ON __SCHEMA_Q__.story_rating_history TO news_domain_runtime;
 END IF;
END
$roles$;
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_stream_inputs (
 revision text NOT NULL, seq integer NOT NULL, title text NOT NULL, summary text NOT NULL,
 embedding real[] NOT NULL CHECK(cardinality(embedding)=1536), PRIMARY KEY(revision,seq),
 FOREIGN KEY(revision,seq) REFERENCES __SCHEMA_Q__.story_assignments(revision,seq)
);
REVOKE ALL ON __SCHEMA_Q__.story_stream_inputs FROM PUBLIC;
DO $stream$
BEGIN
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_domain_runtime') THEN
 GRANT SELECT,INSERT ON __SCHEMA_Q__.story_stream_inputs TO news_domain_runtime;
 END IF;
END
$stream$;
-- Quarantine specific story roots without changing the frozen decisions.
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_exclusions (
 revision text NOT NULL,story_id bigint NOT NULL,reason text NOT NULL,PRIMARY KEY(revision,story_id),
 FOREIGN KEY(revision,story_id) REFERENCES __SCHEMA_Q__.story_assignments(revision,article_id)
);
REVOKE ALL ON __SCHEMA_Q__.story_exclusions FROM PUBLIC;
DO $exclude$
BEGIN
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_web_runtime') THEN
 GRANT SELECT ON __SCHEMA_Q__.story_exclusions TO news_web_runtime;
 END IF;
END
$exclude$;
