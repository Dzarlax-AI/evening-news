# Private extraction service

The Go service handles extraction over an authenticated private HTTP API.
News owns persistence, retries and source configuration. The domain handles
selector learning. The [deployment guide](../deploy/news-extractor/README.md)
covers HTTP-only operation. See the [native worker guide](go-cloak-native-worker.md)
for optional rendering and isolation requirements.

## API compatibility

`POST /v1/extract` requires `Authorization: Bearer <service token>`. The request
contains `request_id`, `url`, optional `content`, `html`, `title`, `source_type`,
`strategy`, `selectors`, `learned_selector`, `learned_method`, `use_browser`,
`budget_ms`, `max_bytes` and `max_chars`. Limits only tighten server limits.
Replay-only injection fields are not part of this API. Source collection and
article extraction are separate operations: an article found through a custom
source is submitted as an article, not a custom listing.

Responses carry `contract_version`, `build_version`, `request_id`, `outcome`,
`original_url`, `final_url`, `result`, selector `observations`,
`needs_selector_study`, optional bounded `study_html`, and an optional error with
`code`, `retryable`, and bounded optional `upstream_status`,
`retry_after_seconds`, `reason`. The result
preserves extracted text, metadata, media, method/provenance and truncation.
Consumers ignore new optional response fields. Required fields and their meaning
are stable within v1. A breaking change needs v2 and an explicit migration.

HTTP errors distinguish invalid input (400), authentication (401), body limits
(413), overload (429) and unavailable/draining service (503). A completed
extraction with no suitable content or a destination failure is a typed outcome,
not an implicit success. News controls durable retries; method fallbacks
inside Go consume one request budget. Request IDs correlate diagnostics and are
not persistent deduplication keys.

Clients bound admission and request time by the remaining operation budget.
A busy extractor or a wait for admission must not consume a processing attempt.
See [article processing](go-article-processing.md) for the retry boundary.

`/health/live`, `/health/ready`, `/version` and `/stats` are private operational endpoints.
Chrome availability is a capability, not a requirement for HTTP-only service.
Never publish the extraction or CDP ports on a public interface.

## Ownership of the compatibility ledger

| IDs | Initial runtime owner | Requirement |
|---|---|---|
| E01–E15 | Go article pipeline | URL admission, article strategies, ordering and alternate-page recovery |
| M01–M04 | Go article and Telegram routes | Metadata, attachments, provenance and caller semantics |
| R01–R02 | Go RSS/Atom collector | Feed acquisition and article normalization |
| T01–T05 | Go Telegram collector | HTTP acquisition, message identity/media and linked expansion |
| C01–C05 | Go Page Monitor route and Go article ingestion | Listing capture/parsing, selector learning callback, bounded collection progress and fenced persistence |
| X01 | Both, at their network boundary | Bounded wire/decoded content, DOM and text; no unbounded cross-service payload |

This table assigns responsibility; it does not claim every live path is verified.
The [method ledger](extraction-methods.md) remains authoritative. Go replay does
not verify live transport, persistent learned state, or durable job behavior.

## Build and isolated container

The build context is **`go/`**, not the repository root. This keeps application
environment files, database backups and publisher captures outside the context.

```sh
docker build -f docker/Dockerfile.extractor --build-arg BUILD_VERSION=<commit> -t evening-news-extractor:<commit> go
```

The final image is a non-root static executable plus CA certificates. It includes
no shell, database client or Python runtime. Release promotion uses an immutable
image digest; do not deploy `latest` or overwrite a promoted tag.

For isolated tests, provide a new test token and run Compose with an explicitly
empty env file. Compose otherwise loads the repository `.env` implicitly.

```sh
export EXTRACTOR_TEST_TOKEN=<dedicated-test-token>
export EXTRACTOR_TEST_VERSION=<commit>
docker compose --project-directory . --env-file /dev/null -f deploy/compose/extractor-test.yml up -d --build --wait
(cd go-tools && go run ./cmd/smoke-extractor-service --endpoint http://127.0.0.1:18080 --expected-build "$EXTRACTOR_TEST_VERSION" --corpus ../tests/fixtures/go-parity/manifest.json)
docker compose --project-directory . --env-file /dev/null -f deploy/compose/extractor-test.yml down
```

On Windows create an empty file under ignored `artifacts/` and pass that path
instead of `/dev/null`. The test Compose has no application, database, scheduler
or sender, and uses a separate network. Its resource limits are test settings,
not validated production sizing. Browser capability is disabled in this minimal
HTTP test stand; dedicated browser tests must use a separate Chrome and verify
request ownership/cleanup. Do not attach the test stand to production networks.

## Independent update and rollback

1. Build/test the new digest with v1 contract fixtures and the Go client adapter.
2. Start the candidate in the private network with its own resource limits,
   `EXTRACTOR_HTTP_ONLY=true` and no Chrome endpoint.
3. Check readiness, build version, authentication and HTTP-only smoke.
4. Switch the Go service endpoint, then drain the previous service. A bounded
   interruption is acceptable during the pilot; zero downtime is not assumed.
5. Roll back by selecting the previous compatible Go service and app digests.
   There is no Python-only route. No database restore or migration is involved.

SIGTERM must stop admission before draining requests. Shutdown deadlines include
cleanup of owned browser resources. Do not kill shared Chrome to clear one job.
Retain the previous image and its API fixture snapshot before any promotion.
Test the previous and candidate versions together before switching.

## Acceptance and measurement

Run Go unit/race/vet checks, Go client and processing regressions, strict
source-golden replay comparisons, a real client/server smoke, overload/cancel/drain
tests and dedicated CDP checks. Measure the Go service and its browser profile
with the same work, limits and concurrency. Record whole-system memory and peak,
Go heap/goroutines, browser targets, latency and CPU; do not infer savings from
Go heap alone.

The code inventory corrected an assumption in the initial plan: article extraction
has no active AI selector generation contract. Page Monitor selector learning
belongs to a separate bounded app path. A `needs_selector_study` response does
not start an LLM workflow in article extraction.

News clients use `EXTRACTION_SERVICE_URL`, `EXTRACTION_SERVICE_TOKEN`,
`EXTRACTION_SERVICE_TIMEOUT_SECONDS` (default/maximum 30),
`EXTRACTION_SERVICE_TOTAL_BUDGET_SECONDS` (default 120, maximum 600). The token
must match the Go server's `EXTRACTOR_SERVICE_TOKEN` (minimum 16 bytes).
Go accepts `LISTEN_ADDR`,
`EXTRACTOR_HTTP_ONLY` (default true), `CHROME_ENDPOINT`,
`EXTRACTOR_MAX_CONCURRENT` and `EXTRACTOR_BROWSER_CONCURRENT`.

Production rollout remains separate from local implementation approval.


### Captured study input and response size

The production article runner omits the optional `study_html` response field.
It preserves `outcome=needs_selector_study`, the study flag and selector
observations. Captured HTML remains available internally to the Go pipeline for
alternative-URL processing, independently of client-side retries.
Returning a near-limit captured page would inflate the JSON envelope and could
hide the intended outcome behind `response_too_large`. No byte or memory limits
are increased.

Article and web result metadata is bounded on success and failure: title and
author each use at most 1 KiB, description 4 KiB, and publication date 128 bytes,
on UTF-8 boundaries. Image URLs over 8 KiB are omitted whole. The trace includes
`metadata_truncated` when these limits change output. Article identity is not
truncated.

Article media retains first-seen order and URL deduplication, with at most 256
items, 8 KiB per raw/resolved URL, 1 KiB per alt text and 256 KiB for the serialized
media array. Oversize URLs are skipped whole; `media_truncated` records omitted or
shortened output. Embedded-video matching scans incrementally so duplicate
matches do not consume slots. Alternate-page discovery retains at most two
candidates during collection and skips raw/resolved URLs over 8 KiB, preventing
long base URLs from multiplying across an unbounded candidate list.
