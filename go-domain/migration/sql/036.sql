-- Operator-imported snapshots. The application has no proposal write path.
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.story_library_proposals (
 run_id bigint NOT NULL,
 batch_id bigint NOT NULL CHECK (batch_id>0),
 story_id bigint NOT NULL,
 revision bigint NOT NULL,
 target_id bigint,
 target_revision bigint,
 payload jsonb NOT NULL CHECK (jsonb_typeof(payload)='object' AND
  coalesce(payload#>>'{preview,action}','') IN ('manual','keep','move','merge','split')),
 PRIMARY KEY(run_id,batch_id,story_id),
 UNIQUE(run_id,story_id,revision),
 FOREIGN KEY(run_id,story_id,revision) REFERENCES __SCHEMA_Q__.story_library_versions,
 FOREIGN KEY(run_id,target_id,target_revision) REFERENCES __SCHEMA_Q__.story_library_versions,
 CHECK ((target_id IS NULL)=(target_revision IS NULL) AND target_id<>story_id),
 CHECK ((target_id IS NOT NULL)=((payload#>>'{preview,action}') IN ('move','merge')))
);
REVOKE ALL ON __SCHEMA_Q__.story_library_proposals FROM PUBLIC;
DO $grant$
BEGIN
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_domain_runtime') THEN
 GRANT SELECT ON __SCHEMA_Q__.story_library_proposals TO news_domain_runtime;
 END IF;
END
$grant$;
