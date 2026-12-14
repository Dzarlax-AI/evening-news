-- A closed attempt retains its full hold and never becomes a paid receipt.
ALTER TABLE __SCHEMA_Q__.story_library_calls ADD COLUMN IF NOT EXISTS failure_code text
 CHECK (failure_code IS NULL OR (unknown AND NOT rejected AND result IS NULL AND nano>0
 AND (failure_code IN ('blocked','usage','burst','vector')
 OR (kind='responses' AND operation ~ '^(classify:[0-9]+|edit:[0-9]+:[0-9]+)$'
 AND failure_code IN ('timeout','lost_response','gateway','operator')))));
DO $grant$
BEGIN
 IF EXISTS (SELECT FROM pg_roles WHERE rolname='news_domain_runtime') THEN
 GRANT UPDATE(failure_code) ON __SCHEMA_Q__.story_library_calls TO news_domain_runtime;
 END IF;
END
$grant$;
