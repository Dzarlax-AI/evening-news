# Upgrading from the legacy profiles

[b66fecf](https://github.com/Dzarlax-AI/evening-news/tree/b66fecf53d253828849fa47dce2f04aa8e44e418) is the last revision with the tools below. Keep that checkout, the matching images, private settings, keys and volumes until you verify the upgrade. No history or schema cleanup is required.

## Before replacing images

### In-app backup removal

The admin backup page, backup APIs and scheduled archive creation have been retired. The old admin bookmark redirects to Settings. Verify external backups of databases, configuration and keys, and preserve existing archive volumes.

Follow the [coordinated restart procedure](go-scheduler.md#retired-backup-schedules). Pause dispatch and new submissions, drain running jobs and stop old producers and workers before replacing the domain, web and background together. Check health, heartbeat, Settings and retained schedules before restoring the prior pause state. Review retained work before rollback because older binaries can dispatch it again.

### Old schedules or v2 extraction tables

At `b66fecf`, finish any required schedule export, import and rollback inventory with `scheduler-bridge` (`NEWS_SNAPSHOT_DATABASE_URL`). Pause dispatch and reconcile outstanding receipts first. For a v2 installation still requiring migration 001, review the hard-coded targets in `scripts/apply_extraction_migration.sh` at that revision before using it. Current installations use `newsctl` or `news-migrate`. The [PostgreSQL upgrade](managed-postgres-upgrade.md) and installer recovery remain separate.

### Story experiments

The pilot, archive replay and library builder no longer run. Their Go embedding and index write helpers were removed. Keep existing replay collections for historical lookups. Reconcile paid calls and finish or stop unfinished work on `b66fecf`. Only that version can run the December archive starter or process work queued by the historical library SQL scripts. Do not enqueue new runs. Reports, costs, reviews, ratings, stored editions and both public story APIs remain available.

### Topic shadow

To keep indexing, replace an empty or `luna` mode with `NEWS_TOPIC_SHADOW_MODE=qdrant-jev` and configure managed OpenAI and Jev credentials. Before enabling `NEWS_TOPIC_SHADOW_ENABLED`:

1. Set `NEWS_TOPIC_SHADOW_DAILY_REQUEST_LIMIT` to at least 2 decisions and `NEWS_TOPIC_SHADOW_EMBEDDING_DAILY_LIMIT` to at least 1 embedding per day.
2. Set `NEWS_TOPIC_SHADOW_QDRANT_URL` and `NEWS_TOPIC_SHADOW_QDRANT_COLLECTION`. The collection name must match `^news_topic_shadow_[a-z0-9_]{1,48}$`. If authentication is required, provide an absolute `NEWS_TOPIC_SHADOW_QDRANT_KEY_FILE` path.
3. Reuse a compatible collection (1,536 dimensions, cosine distance) or choose a fresh name and run `news-domain topic-shadow-index-init` once with the domain configuration. The first scheduled indexing pass checks the collection without creating it. Domain readiness can succeed before this check.

After enabling topic shadow, verify that the first scheduled indexing pass succeeds.

To opt out, disable `NEWS_TOPIC_SHADOW_ENABLED` and remove the mode. Story naming requires OpenAI as the active provider with `gpt-6-luna` as its text model. `news-domain topic-shadow-report [RFC3339-cutoff]` now reads Qdrant/Jev editions. Add `--policy luna-topics-v1` before the optional cutoff to export historical Luna editions.

### AI child process

Remove `NEWS_AI_SOCKET`, `NEWS_AI_TOKEN` and `NEWS_AI_DB_MAX_CONNS` from domain configuration. Use `DB_POOL_SIZE` and `DB_MAX_OVERFLOW` for the shared pool. Replace socket clients and the `news-editorial` stdin command (`GEMINI_MODEL`, `GEMINI_ENDPOINT`) with in-process domain and editorial calls. Configure provider models through setup or admin settings.

## Deployment and tooling

- Replace standalone web, worker, ingestion, processing and scheduler Dockerfiles with the [core targets](../docker/Dockerfile). Use `web`, `executor` and `background`. Remove `compose.ingestion.yml`, `compose.processing.yml`, `compose.scheduler.yml`, `compose.service-mode.yml`, `NEWS_SCHEDULER_DIR` and `SCHEDULER_IMAGE`. Keep the separate scheduler database, `SCHEDULE_DISPATCH_MODE=service` and `BACKGROUND_EXECUTION_MODE=worker`. Remove unused Python executor inputs (`LOG_LEVEL`, `CACHE_DIR`, `CATEGORIZATION_MODEL`, `SOURCE_MANAGER_MODE`, `ARTICLE_INGESTION_MODE`, `ARTICLE_INGESTION_URL`, `ARTICLE_PROCESSING_URL`, `SCHEDULER_ENABLED`). Keep [live role settings](configuration.md). The default profiles no longer mount `app_cache`. Preserve existing volumes and explicitly mount any custom data you still use.
- Replace extractor `compose.{standby,canary,rollback,native-standby,native-canary,python-proxy}.yml` with the [HTTP-only profile or reviewed native deployment](../deploy/news-extractor/README.md). Retire overlay inputs `NEWS_NATIVE_CHROME_ENDPOINT`, `NEWS_NATIVE_NETWORK_ISOLATION_ASSERTION`, `NEWS_NATIVE_PROXY_TOKEN` and `NEWS_NATIVE_PROXY_URL` when migrating the corresponding settings.
- Replace `check-ghcr-tag-absent` and v1 `corerelease.Publish` with [selective publication](core-image-build-and-release.md). Remove checker-only inputs `GHCR_REPOSITORY`, `GHCR_TOKEN`, `GHCR_USERNAME` and `IMAGE_TAG` from retired steps. Image payload checks moved from `check-core-image-inventory` into `vertical-fixture-gate`.
- Go callers should use direct analysis results, Jev classification, stored proposals and review, publication preparation and receipt-backed delivery in place of old wire DTOs, split matching, proposal preview, locale wrappers and `Delivery.Publish`.

## HTTP clients

Upgrade web and domain together. Use private `/internal/web/v1/telegram/configuration` in place of `/internal/web/v1/telegram/settings`. Public admin Telegram settings are unchanged.

| Removed routes | Client action |
| --- | --- |
| `/health/app`, `/api/v1/stats/queue` | Use `/health` and `/api/v1/process/status`. Collect uptime separately. |
| `/auth-status`, `/auth/security-status`, `/docs/oauth2-redirect` | Use `/auth/me` for identity. Remove lockout polling and the obsolete Swagger callback. |
| `/api/v1/stats/extractor`, `/api/v1/system/info`, `/api/v1/system/process-monitor` and its `/cleanup` | Remove these probes and cleanup calls, including the corresponding `/internal/web/v1/system/` paths. Use host monitoring and the browser owner's lifecycle controls. |
| `/api/v1/summaries/{id}`, `/api/v1/process/retry` | Read `/api/v1/summaries/daily`. To retry unfinished work, send `POST /api/v1/articles/{id}/reprocess` with `{"force":false,"reextract_media":false}` and a distinct `Idempotency-Key` per article. Reuse the key for retries of the same request. Omitting `force` repeats completed AI steps. |
| `/api/v1/system/migrations/run` and `/internal/web/v1/migrations/run` | Use the installer or `news-migrate`. |

See the [2026 archive](archive/2026/README.md) for earlier release records.
