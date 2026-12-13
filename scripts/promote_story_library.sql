-- Run after editorial sign-off as owner with psql -X -v ON_ERROR_STOP=1 -v run_id=N.
BEGIN;
SET LOCAL search_path=news,pg_catalog;
SET LOCAL statement_timeout='30s';
LOCK TABLE story_library_runs IN SHARE ROW EXCLUSIVE MODE;
-- Wait for any review of the outgoing run before taking the next
-- statement's snapshot of its review history.
SELECT id FROM story_library_runs WHERE current_run FOR UPDATE;
CREATE TEMP TABLE library_candidate ON COMMIT DROP AS
SELECT id FROM story_library_runs r WHERE id=:'run_id'::bigint AND finished AND through_at=ends_at AND processed=total AND total>0
 AND NOT stopped AND NOT abandoned AND NOT current_run AND NOT live AND catchup_done AND (checkpoint_ok OR total<100)
 AND coalesce(lease_until<=clock_timestamp(),true)
 AND NOT EXISTS (SELECT FROM story_library_calls WHERE run_id=r.id AND unknown)
 AND (SELECT count(*) FROM story_library_items WHERE run_id=r.id AND indexed AND embedding IS NOT NULL AND decision IS NOT NULL)=r.total
 AND EXISTS (SELECT FROM story_library_versions WHERE run_id=r.id)
 -- IDs are anchored to the original source. Never silently break an existing
 -- permalink or replace a reviewed association on a later reconstruction.
 AND NOT EXISTS (
   SELECT FROM story_library_runs old JOIN story_library_versions v ON v.run_id=old.id
   WHERE old.current_run AND (old.id>=r.id OR NOT EXISTS (
     SELECT FROM story_library_versions fresh WHERE fresh.run_id=r.id AND fresh.story_id=v.story_id)))
 AND NOT EXISTS (
   SELECT FROM story_library_runs old JOIN story_library_reviews rev ON rev.run_id=old.id
   WHERE old.current_run AND NOT EXISTS (
     SELECT FROM story_library_reviews fresh WHERE fresh.run_id=r.id AND fresh.story_id=rev.story_id
       AND fresh.article_id=rev.article_id AND fresh.action=rev.action))
FOR UPDATE;
DO $verify$
BEGIN
 IF NOT EXISTS (SELECT FROM library_candidate) THEN
  RAISE EXCEPTION 'Run unavailable for promotion';
 END IF;
END
$verify$;
UPDATE story_library_runs SET current_run=false WHERE current_run;
UPDATE story_library_runs SET current_run=true WHERE id IN (SELECT id FROM library_candidate)
RETURNING id,ends_at,processed,current_run,live;
COMMIT;
