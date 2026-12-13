-- Run once as owner with psql -X -v ON_ERROR_STOP=1 -v cutoff=<ISO timestamp with zone>.
BEGIN;
SET LOCAL search_path=news,pg_catalog;
SET LOCAL statement_timeout='60s';
LOCK TABLE story_library_runs IN SHARE ROW EXCLUSIVE MODE;
CREATE TEMP TABLE library_bounds ON COMMIT DROP AS SELECT :'cutoff'::timestamptz AS stop;
DO $verify$
BEGIN
 IF EXISTS (SELECT FROM story_library_runs WHERE NOT abandoned AND (NOT finished OR live))
 OR EXISTS (SELECT FROM story_library_runs WHERE NOT abandoned AND id>coalesce((SELECT id FROM story_library_runs WHERE current_run),0))
 OR NOT EXISTS (SELECT FROM library_bounds WHERE stop <= now()) THEN
  RAISE EXCEPTION 'Library already initialized or invalid cutoff';
 END IF;
END
$verify$;

-- The 033 archive uses text-embedding-3-small on the same redacted
-- title and summary. Require the matching settled operation as provenance.
CREATE TEMP TABLE library_pick ON COMMIT DROP AS
SELECT a.id, coalesce(t.ready_at,a.fetched_at AT TIME ZONE 'UTC') AS ready_at,
 t.ready_at IS NULL AS approximate, left(a.title,350) AS title, left(a.summary,1100) AS summary,
 CASE WHEN c.id IS NOT NULL AND array_dims(i.embedding)='[1:1536]' AND
 i.title=left(a.title,350) AND i.summary=left(a.summary,1100) THEN i.embedding END AS embedding
FROM articles a CROSS JOIN library_bounds b
LEFT JOIN topic_shadow_inputs t ON t.article_id=a.id
LEFT JOIN story_archive_items i ON i.article_id=a.id
LEFT JOIN story_archive_calls c ON c.operation='vector:'||i.article_id::text AND c.kind='embeddings' AND NOT c.unknown
WHERE a.fetched_at < b.stop AT TIME ZONE 'UTC'
 AND a.processing_state='completed' AND a.processed AND a.summary_processed
 AND a.is_advertisement IS NOT TRUE AND nullif(btrim(a.summary),'') IS NOT NULL
 AND (t.ready_at IS NULL OR t.ready_at<b.stop);

WITH created AS (
 INSERT INTO story_library_runs(started_at,ends_at,total,approximate,model,policy)
 SELECT min(ready_at),(SELECT stop FROM library_bounds),count(*),count(*) FILTER(WHERE approximate),
 'gpt-6-luna','library-v1' FROM library_pick RETURNING id
)
INSERT INTO story_library_items(run_id,seq,article_id,ready_at,approximate,title,summary,embedding)
SELECT r.id,row_number() OVER(ORDER BY p.ready_at,p.id),p.id,p.ready_at,p.approximate,p.title,p.summary,p.embedding
FROM library_pick p CROSS JOIN created r;
SELECT id,started_at,ends_at,total,approximate,(SELECT count(embedding) FROM library_pick) AS reused
FROM story_library_runs ORDER BY id DESC LIMIT 1;
COMMIT;
