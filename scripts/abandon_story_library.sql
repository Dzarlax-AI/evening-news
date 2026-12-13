-- Owner only, after explicitly stopping the run. psql -X -v ON_ERROR_STOP=1 -v run_id=N
BEGIN;
SET LOCAL search_path=news,pg_catalog;
SET LOCAL statement_timeout='30s';
CREATE TEMP TABLE library_abandon ON COMMIT DROP AS
SELECT id FROM story_library_runs WHERE id=:'run_id'::bigint
 AND stopped AND NOT abandoned AND NOT live AND NOT current_run
 AND coalesce(lease_until<=clock_timestamp(),true)
FOR UPDATE;
DO $verify$
BEGIN
 IF NOT EXISTS (SELECT FROM library_abandon)
 OR EXISTS (SELECT FROM story_library_calls c JOIN library_abandon r ON r.id=c.run_id WHERE c.unknown) THEN
  RAISE EXCEPTION 'Cannot abandon this run';
 END IF;
END
$verify$;
UPDATE story_library_runs SET abandoned=true,lease_until=NULL,epoch=epoch+1
WHERE id IN (SELECT id FROM library_abandon) RETURNING id,abandoned;
COMMIT;
