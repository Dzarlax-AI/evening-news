-- Durable copies of expiring source media (Telegram CDN links expire within
-- days). Assets are content-addressed and immutable; news-web serves them.
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.media_assets (
    sha256 CHAR(64) PRIMARY KEY CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    content_type TEXT NOT NULL CHECK (content_type IN ('image/jpeg', 'image/png', 'image/webp', 'image/gif')),
    byte_size INTEGER NOT NULL CHECK (byte_size > 0 AND byte_size <= 5242880),
    bytes BYTEA NOT NULL CHECK (octet_length(bytes) = byte_size),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

-- One bounded receipt per article so unrecoverable media is not retried forever.
CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.media_persist_attempts (
    article_id INTEGER PRIMARY KEY REFERENCES __SCHEMA_Q__.articles(id) ON DELETE CASCADE,
    state TEXT NOT NULL CHECK (state IN ('persisted', 'retry', 'unrecoverable')),
    attempts INTEGER NOT NULL CHECK (attempts > 0 AND attempts <= 1000),
    last_attempt_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

REVOKE ALL ON __SCHEMA_Q__.media_assets, __SCHEMA_Q__.media_persist_attempts FROM PUBLIC;
DO $media_assets_grants$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'news_domain_runtime') THEN
        GRANT SELECT, INSERT ON __SCHEMA_Q__.media_assets TO news_domain_runtime;
        GRANT SELECT, INSERT, UPDATE ON __SCHEMA_Q__.media_persist_attempts TO news_domain_runtime;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'news_web_runtime') THEN
        GRANT SELECT ON __SCHEMA_Q__.media_assets TO news_web_runtime;
    END IF;
END
$media_assets_grants$;
