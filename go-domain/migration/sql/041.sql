-- The last Serbian generation attempt follows the first retry after 5 minutes, not 30.
-- Later dispatches keep the 30 minute pace. A dispatch also waits for the generation
-- backoff (editorial_locale_inputs.next_attempt_at), so it is never spent on a refusal.
CREATE OR REPLACE FUNCTION __SCHEMA_Q__.enqueue_serbian_digest_retry()
RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,__SCHEMA_Q__ AS $retry$
DECLARE r __SCHEMA_Q__.editorial_serbian_retry%ROWTYPE; new_id uuid;
BEGIN
 SELECT x.* INTO r FROM __SCHEMA_Q__.editorial_serbian_retry x
 JOIN __SCHEMA_Q__.editorial_locale_inputs i ON i.russian_edition_id=x.russian_edition_id
 JOIN __SCHEMA_Q__.editorial_digest_editions e ON e.id=x.russian_edition_id AND e.locale='ru'
 LEFT JOIN __SCHEMA_Q__.background_jobs j ON j.id=x.last_job_id
 WHERE x.next_dispatch_at<=now() AND x.dispatches<12
 AND ((i.attempts<3 AND i.last_error IS NOT NULL AND (i.next_attempt_at IS NULL OR i.next_attempt_at<=now())) OR (x.publication_pinned AND x.publication_attempted AND x.delivery_enabled AND EXISTS (
  SELECT 1 FROM __SCHEMA_Q__.editorial_digest_editions sr
  WHERE sr.locale='sr-Latn' AND sr.job_id=e.job_id AND sr.attempt_generation=e.attempt_generation
  AND NOT EXISTS (SELECT 1 FROM __SCHEMA_Q__.digest_delivery_intents d WHERE d.edition_id=sr.id
   AND (d.state='completed' OR EXISTS (SELECT 1 FROM __SCHEMA_Q__.digest_delivery_parts p WHERE p.intent_id=d.id)))
 )))
 AND (x.last_job_id IS NULL OR j.id IS NULL OR j.state IN ('succeeded','failed'))
 ORDER BY x.next_dispatch_at,x.russian_edition_id FOR UPDATE OF x SKIP LOCKED LIMIT 1;
 IF NOT FOUND THEN RETURN false; END IF;
 new_id:=gen_random_uuid();
 INSERT INTO __SCHEMA_Q__.background_jobs(id,kind,payload,idempotency_key,state)
 VALUES(new_id,'serbian_digest_retry',jsonb_build_object('russian_edition_id',r.russian_edition_id),
        'serbian-retry:'||r.russian_edition_id::text||':'||(r.dispatches+1)::text,'queued');
 UPDATE __SCHEMA_Q__.editorial_serbian_retry SET dispatches=dispatches+1,last_job_id=new_id,
  next_dispatch_at=now()+CASE WHEN r.dispatches=0 THEN interval '5 minutes' ELSE interval '30 minutes' END WHERE russian_edition_id=r.russian_edition_id;
 RETURN true;
END $retry$;
REVOKE ALL ON FUNCTION __SCHEMA_Q__.enqueue_serbian_digest_retry() FROM PUBLIC;
