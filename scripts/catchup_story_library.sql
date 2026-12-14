-- Run once as owner with psql -X -v ON_ERROR_STOP=1 -v run_id=N -v cutoff=<ISO timestamp with zone>.
BEGIN;
SET LOCAL search_path=news,pg_catalog;
SET LOCAL statement_timeout='60s';
CREATE TEMP TABLE library_bounds ON COMMIT DROP AS
SELECT id AS run_id,ends_at AS previous_stop, :'cutoff'::timestamptz AS stop,total
FROM story_library_runs WHERE id=:'run_id'::bigint AND finished AND processed=total AND NOT stopped
 AND NOT abandoned AND (checkpoint_ok OR total<100)
 AND NOT current_run AND NOT live AND NOT catchup_done AND coalesce(lease_until<=clock_timestamp(),true)
FOR UPDATE;
DO $verify$
BEGIN
 IF NOT EXISTS (SELECT FROM library_bounds WHERE previous_stop < stop AND stop <= now())
 OR EXISTS (SELECT FROM story_library_calls JOIN library_bounds USING(run_id) WHERE unknown AND coalesce(failure_code,'') NOT IN ('timeout','lost_response','gateway','operator')) THEN
  RAISE EXCEPTION 'Run unavailable for catch-up or invalid cutoff';
 END IF;
END
$verify$;

-- Late discoveries never change history in the frozen window.
WITH picked AS (
 SELECT a.id, greatest(b.previous_stop,coalesce(t.ready_at,a.fetched_at AT TIME ZONE 'UTC')) AS ready_at,
 t.ready_at IS NULL OR t.ready_at<b.previous_stop AS approximate,
 left(a.title,350) AS title, left(a.summary,1100) AS summary,
 CASE WHEN c.id IS NOT NULL AND array_dims(i.embedding)='[1:1536]' AND
 i.title=left(a.title,350) AND i.summary=left(a.summary,1100) THEN i.embedding END AS embedding
 FROM articles a CROSS JOIN library_bounds b LEFT JOIN topic_shadow_inputs t ON t.article_id=a.id
 LEFT JOIN story_archive_items i ON i.article_id=a.id
 LEFT JOIN story_archive_calls c ON c.operation='vector:'||i.article_id::text AND c.kind='embeddings' AND NOT c.unknown
 WHERE a.fetched_at < b.stop AT TIME ZONE 'UTC'
 AND a.processing_state='completed' AND a.processed AND a.summary_processed
 AND a.is_advertisement IS NOT TRUE AND nullif(btrim(a.summary),'') IS NOT NULL
 AND (t.ready_at IS NULL OR t.ready_at<b.stop)
 AND NOT EXISTS (SELECT FROM story_library_items l WHERE l.run_id=b.run_id AND l.article_id=a.id)
), added AS (
 INSERT INTO story_library_items(run_id,seq,article_id,ready_at,approximate,title,summary,embedding)
 SELECT b.run_id,b.total+row_number() OVER(ORDER BY p.ready_at,p.id),p.id,p.ready_at,p.approximate,p.title,p.summary,p.embedding
 FROM picked p CROSS JOIN library_bounds b RETURNING approximate
)
UPDATE story_library_runs r SET ends_at=b.stop,total=r.total+(SELECT count(*) FROM added),
 approximate=r.approximate+(SELECT count(*) FROM added WHERE approximate),catchup_done=true,
 finished=false,reason='',lease_until=NULL
FROM library_bounds b WHERE r.id=b.run_id RETURNING r.id,r.ends_at,r.total,r.approximate,r.finished;
COMMIT;
