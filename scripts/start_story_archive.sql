-- One-shot operator action for the approved December 2026 replay.
-- Run as the news schema owner, with ON_ERROR_STOP enabled.
BEGIN;
SET LOCAL search_path=news,pg_catalog;
SET LOCAL statement_timeout='30s';
WITH bounds AS (
 SELECT started_at AS stop,
 ((started_at AT TIME ZONE 'Europe/Belgrade')-interval '3 months') AT TIME ZONE 'Europe/Belgrade' AS start
 FROM story_pilot WHERE started_at::date=date '2026-12-13'
), picked AS (
 SELECT a.id, coalesce(t.ready_at,a.fetched_at AT TIME ZONE 'UTC') AS ready_at,
 t.ready_at IS NULL AS approximate, left(a.title,350) AS title, left(a.summary,1100) AS summary
 FROM articles a CROSS JOIN bounds b LEFT JOIN topic_shadow_inputs t ON t.article_id=a.id
 WHERE a.fetched_at>=b.start AT TIME ZONE 'UTC' AND a.fetched_at<b.stop AT TIME ZONE 'UTC'
 AND a.processing_state='completed' AND a.processed AND a.summary_processed
 AND a.is_advertisement IS NOT TRUE AND nullif(btrim(a.summary),'') IS NOT NULL
 AND (t.ready_at IS NULL OR t.ready_at<b.stop)
 AND NOT EXISTS (SELECT FROM story_pilot_inputs i WHERE i.article_id=a.id)
), loaded AS (
 INSERT INTO story_archive_items(seq,article_id,ready_at,approximate,title,summary)
 SELECT row_number() OVER(ORDER BY ready_at,id),id,ready_at,approximate,title,summary FROM picked
 RETURNING approximate
)
INSERT INTO story_archive(started_at,ends_at,total,approximate)
SELECT start,stop,(SELECT count(*) FROM loaded),(SELECT count(*) FROM loaded WHERE approximate)
FROM bounds RETURNING started_at,ends_at,total,approximate;
DO $verify$
BEGIN
 IF NOT EXISTS (SELECT FROM story_archive WHERE total=5094)
 OR (SELECT count(*) FROM story_archive_items)<>5094
 OR EXISTS (SELECT FROM story_archive_items,story_archive WHERE ready_at<started_at OR ready_at>=ends_at)
 OR EXISTS (SELECT FROM story_archive_calls) THEN
  RAISE EXCEPTION 'Unexpected historical selection or existing charges';
 END IF;
END
$verify$;
COMMIT;
