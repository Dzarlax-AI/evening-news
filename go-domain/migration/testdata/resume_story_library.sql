-- Owner only. Use after reviewing the first 100 items or repairing the indicated dependency.
-- psql -X -v ON_ERROR_STOP=1 -v run_id=N -v action=checkpoint|index|config
BEGIN;
SET LOCAL search_path=news,pg_catalog;
SET LOCAL statement_timeout='30s';
CREATE TEMP TABLE library_resume ON COMMIT DROP AS
SELECT id, :'action'='checkpoint' AS approve
FROM story_library_runs WHERE id=:'run_id'::bigint
 AND NOT stopped AND NOT abandoned AND NOT finished AND NOT live AND NOT current_run
 AND coalesce(lease_until<=clock_timestamp(),true)
 AND model='gpt-6-luna' AND policy='library-v1'
 AND CASE :'action'
  WHEN 'checkpoint' THEN processed=100 AND NOT checkpoint_ok
    AND reason='Первые 100 материалов обработаны. Ожидается проверка.'
  WHEN 'index' THEN (processed<100 OR checkpoint_ok) AND reason='Проверьте индекс библиотеки.'
  WHEN 'config' THEN (processed<100 OR checkpoint_ok) AND reason='Проверьте профиль AI библиотеки.'
  ELSE false
 END
FOR UPDATE;
DO $verify$
BEGIN
 IF NOT EXISTS (SELECT FROM library_resume)
 OR EXISTS (SELECT FROM story_library_calls c JOIN library_resume r ON r.id=c.run_id WHERE c.unknown AND coalesce(failure_code,'') NOT IN ('timeout','lost_response','gateway','operator'))
 OR EXISTS (SELECT FROM library_resume r WHERE r.approve AND
   (SELECT count(*) FROM story_library_items i WHERE i.run_id=r.id AND i.seq BETWEEN 1 AND 100
    AND i.indexed AND i.decision IS NOT NULL AND i.embedding IS NOT NULL)<>100) THEN
  RAISE EXCEPTION 'Run unavailable for requested resume action';
 END IF;
END
$verify$;
UPDATE story_library_runs r SET reason='',lease_until=NULL,epoch=r.epoch+1,
 checkpoint_ok=r.checkpoint_ok OR c.approve
FROM library_resume c WHERE r.id=c.id RETURNING r.id,r.processed,r.checkpoint_ok;
COMMIT;
