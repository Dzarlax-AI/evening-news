# Go article processing

The Go `background` runtime hosts article processing and its private HTTP API.
The processor owns selection, extraction decisions, retry state and atomic
article/category writes. The [Go domain](go-domain-runtime.md) handles AI,
selector learning, summaries and delivery. See [Core image build and release](core-image-build-and-release.md).

## Request flow

The Go job worker owns the durable job and worker lease. It submits the attempt to Go execution in `background`. In a full cycle, execution runs ingestion first, then starts processing when enabled and polls the receipt. The processor reads canonical job options from PostgreSQL, claims due articles in bounded batches, calls the extractor and the private domain callback, then commits results under the current worker/executor/item fence. AI and extraction never run inside a database transaction.

Supported jobs are `news_processing`, `news_digest` with processing enabled, `article_reprocess`, and `reprocess_failed`. Existing article retry and publication states remain visible to the web/API. Normal cycles retain aggregate success/warning behavior; selected reprocessing retains per-article states. Normal run receipts keep at most 20 outcome samples with accurate total/omitted counts, and legacy error text is projected to finite reason codes without changing the stored article error. Busy admission refunds its attempt; genuine failures retain the finite retry budget. Successful partial stages survive a retry, including reclaimed forced reprocessing. Existing inline HTML media is parsed only after the source text passes its resource bound; stored media and already-completed summaries are preserved. Dry-run candidate inspection does not recover or modify article/claim state. Replaying a run returns its existing receipt, while a conflicting or stale fence is rejected.

See the [versioned internal contract](contracts/article-processing-v1.md) for envelopes and callback identity. AI provider delivery remains potentially ambiguous after a connection loss; durable fencing prevents stale article/category writes, but cannot guarantee exactly-once provider billing.

## Local setup

The [example Compose stack](../deploy/compose/development.yml) includes the processing listener on `background:8094`. Supply distinct `ARTICLE_PROCESSING_TOKEN` and `ARTICLE_AI_TOKEN` secrets. Execution derives the local processing URL from `ARTICLE_PROCESSING_LISTEN`. Processing uses its restricted `PROCESSING_DATABASE_URL`, the fixed domain callback origin `ARTICLE_AI_URL` and extraction service URL/token. Provider credentials stay in the domain. The one-shot migration completes before processing readiness is required; background waits for executor and extractor health without creating an executor/background dependency cycle.

Processing concurrency, batch size, retry policy, date filters and source/cycle limits must match the reviewed deployment configuration. Managed jobs snapshot operational limits when each execution attempt starts. Text limits count Unicode characters rather than UTF-8 bytes. The private service does not connect to CDP or manage a browser.

## Database and deployment

The additive migration installs `article_processing_runs`, `article_processing_items`, and a dedicated SQL fence. Preserve receipt history. Pass the actual schema and the existing domain callback database role explicitly when running [the reviewed SQL template](../deploy/news-processing/provision-runtime-role.sql), for example `psql -v news_schema=<schema> -v news_callback_role=<domain-role> -f deploy/news-processing/provision-runtime-role.sql`. `news_callback_role` is required and must name an existing role; the template checks it before changing roles and grants that role only `EXECUTE` on the fence function. Use a matching `search_path` in the service database URL. The Go runtime role must not own queue tables or have broad article deletion privileges.

The Go domain callback authorizes the active executor job and article claim and validates the bounded input fingerprint. It supports article analysis, extraction context, selector study and feedback. The domain owns provider prompts and parsing. Learning feedback may update extraction metadata, never Article or ArticleCategory.

## Verification and rollback

The [frozen synthetic corpus](../tests/fixtures/article-processing-v1/README.md) records previous Python outcomes. Run Go unit, race, callback, migration and isolated PostgreSQL tests, plus Linux amd64/arm64 builds. The vertical fixture gate uses the real Go processor and fake providers. It checks processing receipts as well as ingestion receipts, resource use, and restart counters. No real sites, providers, messaging, or production database belong in these gates.

A later rollout must separately approve migration, restricted-role provisioning, the exact reviewed image digest, and application configuration. Before reverting to an earlier compatible release, stop or fence Go processing writers and active attempts. Keep article data and receipts; do not reset retries or restore the database. Browser and other shared clients are outside this migration.
