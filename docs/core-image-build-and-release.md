# Core images and release

The three core targets build from `docker/Dockerfile`:

| Target | Local fixture image | Release repository | Runtime responsibility |
| --- | --- | --- | --- |
| `web` | `evening-news-web:consolidation-fixture` | `ghcr.io/dzarlax-ai/rss-web` | Public reader, admin UI and API |
| `background` | `evening-news-background:consolidation-fixture` | `ghcr.io/dzarlax-ai/rss-background` | Scheduler, durable worker, ingestion, processing and execution |
| `executor` | `evening-news-executor:consolidation-fixture` | `ghcr.io/dzarlax-ai/rss-summarizer` | Private Go domain operations, callbacks, analysis and delivery; explicit one-shot migration |

The web and background builds use Go 1.25.6. The private domain build uses Go
1.26.10 and links the editorial and extractor libraries into the domain
binary. The executor runs as UID/GID 10001 on Alpine 3.23 and contains
PostgreSQL 17 and 18 client tools; it selects the dump client for the database server major. The
other core targets run as UID/GID 65532. The separate extractor and shared
browser builds retain their own responsibilities and release paths.

## Historical migration acceptance

A previous Go-only migration candidate passed its PostgreSQL 16 and 17 image
gates, including pipeline, delivery faults, shutdown, strict backup/restore and
final web checks. That historical gate wrote a receipt only after every phase,
image identity check and cleanup succeeded. Subsequent changes require fresh
CI evidence for the exact source revision. This record describes the earlier
pipeline; the current selective catalog and release process is documented
below. A passing synthetic fixture does not establish production acceptance.

## Selective CI workflow

`.github/workflows/docker-build-push.yml` runs on pull requests and pushes to
`main`, including documentation-only changes. The `impact` job checks out the
exact head SHA with complete Git history, resolves the baseline, and invokes
`scripts/ci-core.py plan`. The planner writes a summary and outputs the selected
modules, core targets, extractor fixture target, integration requirement and
whether an exact candidate can be reused. Unknown or incomplete inputs fail
closed. With no explicit full-integration request, an empty selection means no
module tests or image build run; the stable `Core checks` job confirms that
empty result.

Manual dispatch accepts `publish`, `full_integration` and
`bootstrap_fixture`. `publish` is effective only for exact `main` and is
needed only to retry or force a publication (a push to `main` already
publishes);
`full_integration` explicitly requests the reusable gate, and
`bootstrap_fixture` explicitly allows one build when the fingerprinted
extractor fixture is missing.

Selected Go modules run race tests, vet and dependency verification against
PostgreSQL 18, the production server major. `go-domain`, `go` and `go-web` each
get their own job; the remaining selected modules share one job per Go version
(`test_groups` in `scripts/ci-core.py`), so every module still runs with its own
declared Go version. The web module also builds TypeScript assets
required by its tests. When selected, the standalone `news-ingestion` and
`news-processing` binaries are cross-compiled for Linux amd64/arm64 and the
scheduler for Linux amd64 and macOS arm64. These checks replace the former
per-service workflows (`web-api`, `go-article-ingestion`,
`go-article-processing`, `go-scheduler`), whose tests duplicated this matrix. Selected core image targets receive ARM64 cross-build
checks. The candidate image build starts in parallel with module tests;
publication still requires the core checks, and a run whose tests fail never
yields a reusable candidate or gate.

The impact planner selects only images and the integration gate when an image
recipe (`docker/Dockerfile*`, `docker-bake.hcl`, `.dockerignore`) changes, and
only the matching component check when a component workflow changes. Other
CI configuration still falls back to the full selection. For pull requests only,
a module whose selection comes purely from Go package changes runs just the
affected packages and their importers (see `packages` in
[go-tools/ciimpact/README.md](../go-tools/ciimpact/README.md)); main and the
pre-publication run always test whole modules.

After path selection, a non-PR plan (and a PR candidate with a trusted
baseline) is reconciled against the published v2 catalog: a core image whose
source fingerprint differs from the published one is always selected, and a
selected image whose source fingerprint equals the published one is dropped
and reused from the registry (reason `baseline_catalog_fingerprint_unchanged`).
This keeps an unclassified-input full fallback from rebuilding and republishing
images whose inputs did not change; module tests and the integration gate keep
the full selection.
Secondary workflows retain specialized replay, browser, API, callback, native
browser, and standalone architecture checks; they skip package-level race/vet
work when the root matrix already covers that module.

For a pull request that requires full integration, the candidate job first
attempts a mixed catalog using a trusted main publication baseline, independently
of the merge-base used for PR tests. It builds the selected targets and verifies
reused registry identities before use. If baseline metadata or registry access
is unavailable, the PR alone falls back to building all three core images and
the extractor fixture in an isolated legacy bundle. Main never uses this
fallback. PR candidates can be read only by their isolated gate and are never
eligible for publication.

On `main`, the plan compares the head with the latest trusted published
catalog. It builds only core targets whose source fingerprints changed and
reuses unchanged targets by their existing immutable digest. Each target keeps
its own source revision, image ID, digest and fingerprint. A catalog revision
identifies the reviewed component set; it does not claim that reused images
were rebuilt at that revision. When the extractor fingerprint changed, its
fixture is built with the candidate. Otherwise the full gate reuses a fixture
artifact keyed by the exact source fingerprint. Missing fixture state blocks
the gate unless `bootstrap_fixture` was explicitly requested.

The reviewed-main exact-SHA candidate contains the impact plan, raw and
normalized baseline, catalog, metadata and saved image archive. A PR candidate
contains either the verified mixed catalog or the complete isolated legacy
bundle. Its origin remains a PR and cannot authorize publication. Candidate lookup
verifies artifact provenance and reuses a main candidate only when the plan
and baseline still match. The root workflow uses an exact-SHA concurrency
group to prevent duplicate candidate lifecycles for the same head. The
candidate job also looks up an existing successful gate for the exact catalog
key (always none on a pull request), so no separate job sits between the
candidate and the full gate.

### Build layer cache

The candidate build uses a BuildKit layer cache in GitHub Actions cache, one
scope per image (`core-web`, `core-background`, `core-executor`). Only runs on
`main` (merge pushes and dispatches) write it, with `mode=max`; pull requests
read it and never write. The cache cannot change what is accepted or
published:

- It only lets BuildKit skip rebuilding a layer whose cache key (instruction,
  build args including `REVISION`, input file checksums, resolved base-image
  digest) already has a result. Base image tags are still resolved on every
  build, so a moved tag invalidates the cache.
- The candidate is still identified by the image IDs it produces. The gate
  restores that saved archive and the publisher restores the same archive and
  re-verifies every image ID before pushing, so acceptance and publication
  use the same digest as before.
- GitHub restricts a run on `main` to caches written from `main`. A pull
  request (or a branch) can write only into its own ref's scope, which `main`
  never reads, so a published image can only contain layers that reviewed
  code produced. Pull-request candidates may read a PR-scoped entry, but they
  are never eligible for publication.
- Cache export errors are ignored (`ignore-error=true`); a missing or evicted
  cache only means a full rebuild.

## Catalog and acceptance receipt

The release catalog is schema version 2. It contains all three targets on
`linux/amd64`, with per-image repository, revision, image ID, registry digest,
source fingerprint and origin (`built` or `reused`). Built targets identify
the candidate SHA and have no registry digest before publication. Reused
targets retain their prior revision, digest and image identity. The catalog
also records its baseline revision.

The main full acceptance gate consumes that exact candidate catalog and key.
For a pull request, it consumes either the verified mixed catalog or an isolated
legacy bundle bound to the head SHA and all three built image identities. The gate runs the vertical
image fixture, managed-adoption acceptance and managed settings-recovery
fixtures on PostgreSQL 18. The vertical fixture captures every component identity
before and after the test. The final receipt is accepted only after all gate
and recovery jobs pass. For main, the receipt
key binds the catalog, which binds the complete tested image combination,
including reused images. A legacy PR receipt binds its head SHA and the three
locally built image identities. Artifact provenance prevents a PR receipt from
authorizing publication in either mode.

`.github/workflows/core-integration.yml` is reusable and manually callable.
Workflow calls provide `head_sha`, `candidate_run_id`, `candidate_artifact`,
`catalog_key`, `is_pr` and optional `bootstrap_fixture`. Manual dispatch on
`main` requires the SHA, candidate run and artifact, and catalog key. It
publishes an accepted gate artifact only after the full acceptance and
recovery jobs pass. Successful gates are reusable for the same catalog key.

The extractor fixture is reused by exact fingerprint. Its archive records the
fingerprint and image ID and is checked before use. The first fixture for a
fingerprint requires a candidate that already contains it or an explicit
bootstrap request; the gate does not silently rebuild a missing unchanged
fixture.

## Artifact trust and baseline resolution

`go-tools/cmd/ci-artifacts` provides `baseline`, `find` and `download`. It
verifies repository identity, workflow path, event, run status, head SHA,
artifact metadata digest and commit ancestry. It rejects expired, incomplete,
truncated or ambiguous artifact history and safely extracts downloaded ZIPs.

The release manifest artifact has a requested retention of 90 days; repository
policy can shorten it, and deletion can remove it earlier. Artifact discovery
is bounded at 20 pages of 100 repository-wide artifacts, including unrelated
workflows. If the authoritative baseline expires, is deleted, or cannot be
resolved within that bound, both main impact planning and publication stop.
There is currently no implemented core-baseline bootstrap or durable catalog
store. Recovery requires a separately reviewed procedure that restores trusted
provenance and verifies all image identities; it must not fall back to older
or untrusted metadata. `bootstrap_fixture` only restores the auxiliary extractor
fixture and cannot recover a core baseline.

Only a successful reviewed-main publication workflow can provide the trusted
baseline. The narrow in-progress PR candidate exception is limited to reading
that candidate for its own isolated gate.

The CLI takes explicit repository and checkout identities:

```sh
ci-artifacts baseline --repository OWNER/REPO --root PATH --head SHA [--output FILE]
ci-artifacts find --repository OWNER/REPO --root PATH --head SHA --kind KIND [--key SHA256] [--current-run-id ID] [--output FILE]
ci-artifacts download --repository OWNER/REPO --root PATH --head SHA --kind KIND --run-id ID --name NAME --output PATH [--current-run-id ID] [--allow-current-pr-only-for-gate]
```

`KIND` is `candidate`, `gate` or `fixture`.

`scripts/ci-core.py` orchestrates the workflow operations:

| Subcommand | Operation |
| --- | --- |
| `plan` | Resolve the PR merge-base or trusted main baseline, run the impact planner and select reuse/build work |
| `candidate` | Build selected images or restore a matching exact-SHA candidate, then save its catalog and metadata |
| `lookup-gate` | Find a successful gate for the exact catalog key |
| `gate` | Restore the candidate, verify identities, obtain the fingerprinted extractor fixture, and run full acceptance |
| `publish` | Restore the accepted candidate and gate, then invoke the selective publisher without rebuilding |
| `baseline` | Resolve the current trusted publication catalog; called again while publication holds the global lock |

The Go planner is available as `go-tools/cmd/ci-impact`; it requires full
`base` and `head` commit IDs and emits modules, targets, fixture targets,
checks, fingerprints, reasons and fallback status. The catalog tool
`go-tools/cmd/core-image-catalog` has `prepare` and `normalize-v1` commands.
The latter accepts a legacy v1 manifest only after validating its three
registry objects and source fingerprints. Unknown catalog versions fail
closed.

## Publication

Core publication runs automatically on every push to `refs/heads/main`
(normally a merged pull request), and also through `workflow_dispatch` on
exact `refs/heads/main` with `publish=true`. Both paths go through the same
gates. It reuses a trusted exact-SHA candidate
when its impact plan and baseline match and requires a successful gate for its
catalog key. Publication does not repeat the module tests, full gate or image
build when those accepted artifacts are available. Only targets marked
`built` are published; reused digests and revisions remain unchanged. A push
whose plan selects no core target (documentation, tests or unchanged image
fingerprints) publishes nothing and emits no manifest. A published run uploads
`release-images-<sha>`, which becomes the next baseline whether it came from a
push or a dispatch. Deployment is not automatic: the server pins images by
digest, taken from that manifest.

All runs on `main` (pushes and dispatches) share one workflow concurrency
group, so a second merge waits for the first run, including its publication,
and then plans against the baseline that run published. A newer queued `main`
run replaces an older queued one, since it contains the same commits; a
replaced run shows as cancelled. A dispatch without `publish=true` can replace
a queued push run in the same way; the next push or a `publish=true` dispatch
then publishes those commits.

The publisher has `packages: write` permission only in its own job. A global
`core-image-publication` concurrency group serializes publication across
different SHAs. While holding that lock, the publisher resolves the latest
baseline again before the first push and before writing the final catalog. If
the baseline moved, publication fails and needs a fresh candidate and gate
(re-run the whole workflow run, or dispatch `publish=true` on `main`);
stale or ambiguous state blocks publication. Selected immutable SHA
tags are checked before mutation. Existing tags are accepted only when their
registry content can be reconciled to the exact accepted image identity; they
are never overwritten. The full catalog manifest is emitted only after every
selected push succeeds.

The extractor and shared-browser publishers remain separate workflows. On
ordinary PR/push runs, each builds its image only when its own image inputs
change. An explicit standalone manual publish on `main` is a deliberate
rebuild exception. The core publisher does not publish either standalone
image.

## Local build

When resources permit, build the complete local core graph with:

```sh
REVISION="$(git rev-parse HEAD)" PLATFORM=linux/amd64 \
  docker buildx bake -f docker-bake.hcl --set '*.platform=linux/amd64' --load
```

Building does not run acceptance or publish an image. The Compose example uses
an explicit `news-migrate` one-shot service before the runtime starts; it does
not perform automatic schema migration from web or domain startup. Database
roles and their secrets stay separate. See the [News deployment guide](../deploy/news/README.md)
for local database preparation and runtime environment mapping.

## Verification status

The workflows, selector and artifact checks have local implementation checks,
including workflow parsing/linting and focused unit tests. No GitHub Actions
run, core image publication or production rollout is claimed by this document.
Local CI validation does not replace the separate GitHub run and user-path
acceptance required for release.
