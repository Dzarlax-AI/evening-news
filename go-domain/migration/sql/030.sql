-- Selector callbacks lock the ingestion run and its custom source with
-- SELECT ... FOR UPDATE / FOR SHARE. PostgreSQL requires UPDATE on at least one
-- column for any locking read, so grant only the immutable key column.
DO $domain_fence_locks$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'news_domain_runtime') THEN
        GRANT UPDATE (id) ON __SCHEMA_Q__.article_ingestion_runs, __SCHEMA_Q__.sources
            TO news_domain_runtime;
    END IF;
END
$domain_fence_locks$;
