-- Neutral story names are written by news-domain and only read by the web role.
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_names (
 revision text NOT NULL REFERENCES __SCHEMA_Q__.story_editions,
 story_id bigint NOT NULL,
 locale text NOT NULL CHECK (locale IN ('ru','sr-Latn')),
 name text NOT NULL CHECK (char_length(name) BETWEEN 3 AND 120),
 basis integer NOT NULL CHECK (basis > 0),
 named_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (revision, story_id, locale),
 FOREIGN KEY (revision, story_id) REFERENCES __SCHEMA_Q__.story_assignments(revision, article_id)
);
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_name_calls (
 id bigserial PRIMARY KEY,
 operation text NOT NULL,
 kind text NOT NULL,
 nano bigint NOT NULL CHECK (nano >= 0),
 input_tokens bigint,
 output_tokens bigint,
 unknown boolean NOT NULL DEFAULT true,
 sent_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS story_name_calls_day ON __SCHEMA_Q__.story_name_calls(sent_at);
REVOKE ALL ON __SCHEMA_Q__.story_names, __SCHEMA_Q__.story_name_calls FROM PUBLIC;
DO $names$
BEGIN
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_web_runtime') THEN
 GRANT SELECT ON __SCHEMA_Q__.story_names TO news_web_runtime;
 END IF;
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_domain_runtime') THEN
 GRANT SELECT, INSERT, UPDATE ON __SCHEMA_Q__.story_names TO news_domain_runtime;
 -- Candidate selection skips stories an operator excluded from the edition.
 GRANT SELECT ON __SCHEMA_Q__.story_exclusions TO news_domain_runtime;
 GRANT USAGE, SELECT ON SEQUENCE __SCHEMA_Q__.story_name_calls_id_seq TO news_domain_runtime;
 GRANT SELECT, INSERT, UPDATE(nano,unknown,input_tokens,output_tokens) ON __SCHEMA_Q__.story_name_calls TO news_domain_runtime;
 END IF;
END
$names$;
