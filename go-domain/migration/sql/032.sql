-- No row means disabled. Only the operator may arm the one-shot window.
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_pilot (
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 started_at timestamptz NOT NULL DEFAULT transaction_timestamp(),
 ends_at timestamptz NOT NULL DEFAULT transaction_timestamp()+interval '168 hours',
 undo_branch bigint,
 stopped boolean NOT NULL DEFAULT false,
 epoch bigint NOT NULL DEFAULT 0,
 lease_until timestamptz,
 through_at timestamptz,
 reason text NOT NULL DEFAULT '',
 snapshot jsonb NOT NULL DEFAULT '{}',
 CHECK (ends_at=started_at+interval '168 hours')
);
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_pilot_calls (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 operation text UNIQUE NOT NULL,
 kind text NOT NULL,
 sent_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 nano bigint NOT NULL CHECK(nano>=0),
 input_tokens bigint NOT NULL DEFAULT 0,
 output_tokens bigint NOT NULL DEFAULT 0,
 vector real[],
 unknown boolean NOT NULL DEFAULT true
);
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_pilot_inputs (
 article_id bigint NOT NULL,
 PRIMARY KEY(article_id,claim_token),
 claim_token uuid NOT NULL,
 ready_at timestamptz NOT NULL,
 embedding real[] NOT NULL,
 decision jsonb NOT NULL
);
REVOKE ALL ON __SCHEMA_Q__.story_pilot, __SCHEMA_Q__.story_pilot_inputs, __SCHEMA_Q__.story_pilot_calls FROM PUBLIC;
DO $grant$
BEGIN
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_domain_runtime') THEN
 GRANT SELECT, UPDATE(epoch,lease_until,through_at,reason,snapshot) ON __SCHEMA_Q__.story_pilot TO news_domain_runtime;
 GRANT SELECT, INSERT ON __SCHEMA_Q__.story_pilot_inputs TO news_domain_runtime;
 GRANT SELECT ON SEQUENCE __SCHEMA_Q__.story_pilot_calls_id_seq TO news_domain_runtime;
 GRANT SELECT, INSERT, UPDATE(nano,unknown,input_tokens,output_tokens,vector) ON __SCHEMA_Q__.story_pilot_calls TO news_domain_runtime;
 END IF;
END
$grant$;
