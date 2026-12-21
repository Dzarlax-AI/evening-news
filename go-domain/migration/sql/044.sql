-- Feed, search and public RSS order by this key (go-web repositories
-- articleOrderKey). Keep both expressions identical.
CREATE INDEX IF NOT EXISTS idx_articles_feed_effective_time ON __SCHEMA_Q__.articles ((
 CASE WHEN published_at = date_trunc('day', fetched_at) THEN fetched_at
 WHEN published_at <= fetched_at THEN published_at ELSE fetched_at END) DESC NULLS LAST, id DESC);
