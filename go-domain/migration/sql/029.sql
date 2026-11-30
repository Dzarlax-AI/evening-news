CREATE TABLE IF NOT EXISTS __SCHEMA_Q__.related_news_feedback (
    source_article_id INTEGER NOT NULL REFERENCES __SCHEMA_Q__.articles(id) ON DELETE CASCADE,
    related_article_id INTEGER NOT NULL REFERENCES __SCHEMA_Q__.articles(id) ON DELETE CASCADE,
    similarity_score DOUBLE PRECISION NOT NULL CHECK (similarity_score >= -1 AND similarity_score <= 1),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (source_article_id, related_article_id),
    CHECK (source_article_id <> related_article_id)
);

CREATE INDEX IF NOT EXISTS idx_related_news_feedback_created
    ON __SCHEMA_Q__.related_news_feedback (created_at DESC, source_article_id, related_article_id);
CREATE INDEX IF NOT EXISTS idx_related_news_feedback_related_article
    ON __SCHEMA_Q__.related_news_feedback (related_article_id);

REVOKE ALL ON __SCHEMA_Q__.related_news_feedback FROM PUBLIC;
DO $related_feedback_grants$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'news_domain_runtime') THEN
        GRANT SELECT, INSERT ON __SCHEMA_Q__.related_news_feedback TO news_domain_runtime;
    END IF;
END
$related_feedback_grants$;
