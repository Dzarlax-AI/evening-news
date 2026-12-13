-- Empty until an operator freezes the input window. Runtime cannot arm,
-- extend, promote, approve or enable recurring processing.
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_library_runs (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 started_at timestamptz NOT NULL,
 ends_at timestamptz NOT NULL CHECK (started_at < ends_at),
 through_at timestamptz,
 stopped boolean NOT NULL DEFAULT false,
 abandoned boolean NOT NULL DEFAULT false,
 finished boolean NOT NULL DEFAULT false,
 reason text NOT NULL DEFAULT '',
 epoch bigint NOT NULL DEFAULT 0,
 lease_until timestamptz,
 processed integer NOT NULL DEFAULT 0,
 total integer NOT NULL,
 approximate integer NOT NULL,
 checkpoint_ok boolean NOT NULL DEFAULT false,
 catchup_done boolean NOT NULL DEFAULT false,
 live boolean NOT NULL DEFAULT false,
 current_run boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT now(),
 model text NOT NULL DEFAULT 'gpt-6-luna',
 policy text NOT NULL DEFAULT 'library-v1',
 CHECK (NOT abandoned OR (stopped AND NOT current_run AND NOT live)),
 CHECK (processed BETWEEN 0 AND total),
 CHECK (approximate BETWEEN 0 AND total)
);
CREATE UNIQUE INDEX IF NOT EXISTS story_library_current ON __SCHEMA_Q__.story_library_runs(current_run) WHERE current_run;
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_library_items (
 run_id bigint NOT NULL REFERENCES __SCHEMA_Q__.story_library_runs,
 seq integer NOT NULL,
 article_id bigint NOT NULL,
 ready_at timestamptz NOT NULL,
 approximate boolean NOT NULL,
 title text NOT NULL,
 summary text NOT NULL,
 embedding real[],
 decision jsonb,
 indexed boolean NOT NULL DEFAULT false,
 PRIMARY KEY (run_id,seq),
 UNIQUE (run_id,article_id)
);
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_library_calls (
 run_id bigint NOT NULL REFERENCES __SCHEMA_Q__.story_library_runs,
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 operation text NOT NULL,
 kind text NOT NULL,
 sent_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 nano bigint NOT NULL CHECK (nano >= 0),
 unknown boolean NOT NULL DEFAULT true,
 input_tokens bigint NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
 output_tokens bigint NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
 result jsonb,
 rejected boolean NOT NULL DEFAULT false,
 CHECK (NOT rejected OR (NOT unknown AND nano=0 AND result IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS story_library_active_operation
 ON __SCHEMA_Q__.story_library_calls(run_id,operation) WHERE NOT rejected;
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_library_versions (
 run_id bigint NOT NULL REFERENCES __SCHEMA_Q__.story_library_runs,
 story_id bigint NOT NULL,
 revision bigint NOT NULL,
 available_at timestamptz NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT now(),
 data jsonb NOT NULL,
 PRIMARY KEY (run_id,story_id,revision)
);
CREATE INDEX IF NOT EXISTS story_library_asof ON __SCHEMA_Q__.story_library_versions(run_id,story_id,available_at DESC,revision DESC);
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_library_reviews (
 run_id bigint NOT NULL REFERENCES __SCHEMA_Q__.story_library_runs,
 story_id bigint NOT NULL,
 article_id bigint NOT NULL,
 revision bigint NOT NULL,
 action text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (run_id,story_id,revision)
);
REVOKE ALL ON __SCHEMA_Q__.story_library_runs, __SCHEMA_Q__.story_library_items, __SCHEMA_Q__.story_library_calls,
 __SCHEMA_Q__.story_library_versions, __SCHEMA_Q__.story_library_reviews FROM PUBLIC;
DO $grant$
BEGIN
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_domain_runtime') THEN
 GRANT SELECT, UPDATE(epoch,lease_until,processed,reason,through_at,finished) ON __SCHEMA_Q__.story_library_runs TO news_domain_runtime;
 GRANT SELECT, UPDATE(embedding,decision,indexed) ON __SCHEMA_Q__.story_library_items TO news_domain_runtime;
 GRANT SELECT ON SEQUENCE __SCHEMA_Q__.story_library_calls_id_seq, __SCHEMA_Q__.story_library_runs_id_seq TO news_domain_runtime;
 GRANT SELECT, INSERT, UPDATE(nano,unknown,input_tokens,output_tokens,result,rejected) ON __SCHEMA_Q__.story_library_calls TO news_domain_runtime;
 GRANT SELECT, INSERT ON __SCHEMA_Q__.story_library_versions, __SCHEMA_Q__.story_library_reviews TO news_domain_runtime;
 END IF;
END
$grant$;
