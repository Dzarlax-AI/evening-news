-- An operator loads the fixed historical slice and arms this row together.
-- Neither the web role nor the runner may change the window or approval.
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_archive (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 started_at timestamptz NOT NULL,
 ends_at timestamptz NOT NULL CHECK (started_at < ends_at),
 through_at timestamptz,
 stopped boolean NOT NULL DEFAULT false,
 finished boolean NOT NULL DEFAULT false,
 reason text NOT NULL DEFAULT '',
 epoch bigint NOT NULL DEFAULT 0,
 lease_until timestamptz,
 processed integer NOT NULL DEFAULT 0,
 total integer NOT NULL,
 approximate integer NOT NULL,
 snapshot jsonb NOT NULL DEFAULT '{}',
 checkpoint_ok boolean NOT NULL DEFAULT false,
 CHECK (processed BETWEEN 0 AND total),
 CHECK (approximate BETWEEN 0 AND total)
);
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_archive_items (
 seq integer PRIMARY KEY,
 article_id bigint UNIQUE NOT NULL,
 ready_at timestamptz NOT NULL,
 approximate boolean NOT NULL,
 title text NOT NULL,
 summary text NOT NULL,
 embedding real[],
 decision jsonb
);
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_archive_calls (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 operation text UNIQUE NOT NULL,
 kind text NOT NULL,
 sent_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 nano bigint NOT NULL CHECK (nano >= 0),
 unknown boolean NOT NULL DEFAULT true,
 input_tokens bigint NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
 output_tokens bigint NOT NULL DEFAULT 0 CHECK (output_tokens >= 0)
);
REVOKE ALL ON __SCHEMA_Q__.story_archive, __SCHEMA_Q__.story_archive_items, __SCHEMA_Q__.story_archive_calls FROM PUBLIC;
DO $grant$
BEGIN
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_domain_runtime') THEN
 GRANT SELECT, UPDATE(epoch,lease_until,processed,snapshot,reason,through_at,finished) ON __SCHEMA_Q__.story_archive TO news_domain_runtime;
 GRANT SELECT, UPDATE(embedding,decision) ON __SCHEMA_Q__.story_archive_items TO news_domain_runtime;
 GRANT SELECT ON SEQUENCE __SCHEMA_Q__.story_archive_calls_id_seq TO news_domain_runtime;
 GRANT SELECT, INSERT, UPDATE(nano,unknown,input_tokens,output_tokens) ON __SCHEMA_Q__.story_archive_calls TO news_domain_runtime;
 END IF;
END
$grant$;
