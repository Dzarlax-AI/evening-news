# Go scheduler component

The managed and development profiles run the Go scheduler inside `background`.
It has a private HTTP API and owns calendars and reliable command dispatch.
It has no access to News articles, background jobs, Gemini, Telegram, or the
browser. Its HTTP wire format is specified in the
[versioned contract](go-scheduler-contract.md).

The scheduler stores state in a separate PostgreSQL database/schema. See the
[standalone release record](archive/2026/releases/RELEASE_2026-10-23.md) for the earlier deployment.

## Core image publication

On pushes to `main`, the core workflow automatically publishes changed targets
(`web`, `background`, `executor`) after the required checks and acceptance gate.
Pull requests run checks only. A manual dispatch on `main` can request publication.
See the [core image release guide](core-image-build-and-release.md).

## Ownership and execution

```mermaid
flowchart LR
    Admin[News admin facade] --> Scheduler[Go scheduler API]
    Scheduler <--> Store[(Scheduler-owned schema)]
    Scheduler -->|command + occurrence ID| Ingress[News service adapter]
    Ingress --> Jobs[(News durable jobs)]
    Jobs --> Worker[Go queue worker component]
    Ingress -->|durable acceptance receipt| Scheduler
    Scheduler --> Other[Another configured consumer]
```

A calendar becomes a concrete occurrence at its scheduled time. The scheduler
writes that occurrence, its outgoing command, and the next due time in one
transaction. HTTP happens after commit. A dispatcher lease fences stale attempts;
retries preserve the occurrence ID and immutable envelope. Outbox availability,
claim leases, fencing, and Retry-After interpretation use PostgreSQL time;
relative retry delays are rebased onto that clock, including operator retry.

A valid receipt means that the consumer durably accepted work. It does not mean
the work succeeded. News reports execution results from its own job records.
The Go worker owns jobs and recovery. Background orchestrates processing,
and the Go domain handles AI and delivery, including ambiguous send outcomes.

Daily schedules now follow local civil dates. When a configured wall time is
ambiguous during an autumn fold, the first instant is the day's occurrence; if
that instant has passed, the second fold instant is skipped. A nonexistent wall
time during a spring gap is shifted forward by the transition's actual offset
change (60 minutes in Belgrade, 30 minutes in Lord Howe). A fully skipped local
date has no occurrence; a gap adjustment that would cross local midnight is
also skipped to prevent two occurrences on one local date. Daily weekday filters
use the local calendar date.
Hourly, weekly, and interval calculations are unchanged. Imports preserve their
stored `next_due_at` exactly; the civil-time policy is applied when the scheduler
calculates the next due time after an occurrence. After a daily occurrence, the
next due date must follow the local date represented by that occurrence's
`scheduled_for`, even when the imported instant used a stale UTC offset.

The services may share one PostgreSQL server. Use different database roles and
schemas: the scheduler role must not read or write the News schema, and the News
role must not write scheduler tables. The scheduler creates only its own schema
objects. Provision schema ownership and credentials outside the application;
never give either runtime a database superuser account.

## Configuration

Scheduler settings:

| Variable | Meaning |
|---|---|
| `SCHEDULER_DATABASE_URL` | PostgreSQL DSN for the scheduler role, using `postgres://` or `postgresql://` |
| `SCHEDULER_DB_SCHEMA` | Explicit scheduler-owned schema |
| `SCHEDULER_API_TOKEN` | Token for calendar/control/inventory API access |
| `SCHEDULER_TARGET_ALIASES` | Static comma-separated consumer aliases |
| `SCHEDULER_TARGET_NEWS_WORKER_URL` | News adapter endpoint for alias `news-worker` |
| `SCHEDULER_TARGET_NEWS_WORKER_TOKEN` | Consumer-scoped token; separate from the calendar API token |
| `SCHEDULER_START_PAUSED` | Initial control state only; persisted state wins after initialization |
| `SCHEDULER_ALLOW_HTTP_TARGETS` | Explicit opt-in for statically configured HTTP targets on private networks |
| `LISTEN_ADDR` | Private API listener, default `:8080` |

HTTPS targets are the default. Schedule clients select aliases, never arbitrary
URLs or headers. Redirects are not followed. Keep the listener private and do not
publish a public router for this service. Neither status nor logs should expose
target credentials, database credentials, or application payloads.

News settings:

| Variable | Meaning |
|---|---|
| `BACKGROUND_EXECUTION_MODE=worker` | Preserve the separate execution worker |
| `SCHEDULE_DISPATCH_MODE=service` | Use the scheduler service facade |
| `SCHEDULER_API_URL` | Private scheduler API base URL |
| `SCHEDULER_API_TOKEN` | Scheduler calendar/control API token |
| `SCHEDULER_API_ALLOW_HTTP` | Explicit opt-in for a private HTTP scheduler endpoint |
| `SCHEDULED_JOBS_TOKEN` | Token accepted only by the News scheduled-command adapter |
| `SCHEDULED_JOBS_RECEIPT_LIMIT` | Durable receipt capacity, default and maximum 100,000 |
| `SCHEDULER_HTTP_TIMEOUT_SECONDS` | Bounded scheduler client timeout, default 5 seconds |

The News endpoint is `POST /api/v1/internal/scheduled-jobs`. It requires the
consumer-scoped bearer token, independently of administrator login. It validates
the envelope and supported News operations before writing anything. The accepted
operations are `news_processing`, `news_digest`, `telegram_digest`, and
`reprocess_failed`.

## Retired backup schedules

Backups run outside the application. Before upgrading, verify system-level coverage for databases, configuration and keys. Preserve any existing archive volume. The new Compose files leave it unmounted. Do not prune it.

Use a coordinated restart. Old producers can still enqueue or dispatch work and old workers can try to create archives. Mixed releases are unsafe.

1. Record the scheduler pause state. Pause dispatch and prevent new submissions. Let running jobs finish while their dependencies are still available. Stop old web and background processes, including any standalone scheduler or worker.
2. Replace the domain service and start matching web and background versions. Keep existing volumes and keys. No schema change, queue cleanup or manual retirement of old definitions is needed.
3. Check health, worker heartbeat and the authenticated Settings schedule list. Check for previously repurposed keys as described below. Restore the prior pause state and verify a normal scheduled receipt when scheduling is enabled.

The admin UI hides `backup` schedules. For the `news-worker` target the scheduler ignores them and excludes their outstanding occurrences from dispatch, retry, capacity and pending counts. A queued job finishes once as `failed` with `invalid_job`, without calling the executor or sending an alert. History and outbox records remain stored. Before rollback, pause scheduling and review retained work because older binaries can resume dispatch.

For settings recovery, recreate all definitions disabled as usual. Leave the retired ones disabled even if the archive records them as enabled. Activation returns `422`.

### Previously reused keys

An unaccepted retired occurrence still occupies its key after the definition is deleted. PUT and import return `409 retired_schedule_key` for a replacement on that key. A definition repurposed before this upgrade may already be stuck. To identify just those keys, run this read-only check in the scheduler database using the configured scheduler schema (shown here with its managed name).

```sql
SELECT s.schedule_key
FROM scheduler_service.schedules s
JOIN scheduler_service.occurrences o USING (schedule_key)
WHERE o.target_alias = 'news-worker' AND o.operation = 'backup'
  AND o.status <> 'accepted'
  AND NOT (s.target_alias = 'news-worker' AND s.operation = 'backup');
```

For each match, keep dispatch paused. Read the definition through the authenticated scheduler API and retain its intended enabled state, calendar, target, operation and payload. Disable it using its current revision and unchanged target and operation. Create the replacement disabled with `expected_revision: 0` under a fresh key. For News use an unused `news:<operation>` or `news:<positive-integer>` key. Verify the new definition, then delete only the obsolete definition with its latest revision. Keep the occurrence and job history intact. Enable the replacement only if previously intended, verify its next due time is in the future and confirm only one schedule maps to that task before resuming. Do not replay, acknowledge or delete retained occurrences.

## Retries and receipts

Delivery is at least once; consumer acceptance is idempotent. If the HTTP response
is lost after News commits, a repeated occurrence returns the original job ID.
A reused occurrence ID with different content is rejected. Queue saturation or
an unavailable worker leaves the scheduler command pending for later delivery.

News keeps compact receipt tombstones independently of terminal job retention.
Otherwise a response lost for longer than the job retention period could create
another job when retried. Tombstones contain occurrence identity, envelope hash,
and job identity; they do not contain article content or tokens. New acceptance
fails closed when receipt capacity is reached. There is no automatic receipt
purge without a protocol proving that replay protection is no longer needed.

Authentication and permanently invalid commands become visible blocked outbox
entries rather than rapid retries. Pending and blocked entries are not removed
by age. Operator retry preserves the same occurrence identity; accepted commands
must not be replayed as new work. Global pause retains all state and prevents
new occurrences and dispatch; it does not cancel an HTTP request already in
flight or undo an already accepted News job.

## Migration and rollback

The scheduler owns schedule CRUD, status and dispatch in its separate database.
Finish any legacy calendar import and rollback inventory [before upgrading](upgrading.md).
Pause dispatch, wait for active leases to drain and account for pending, blocked
and accepted occurrences, including jobs for deleted schedules. Export current calendar configuration and next due
times into an isolated inventory before restoring a previously approved
Go-compatible release. There is no Python calendar runtime to resume. Never
restore an old configuration snapshot blindly, delete outbox entries, or discard jobs.
The shared collector, browser, egress gateway, and their clients are outside the
scheduler rollout.

## Verification

The scheduler has Go tests and race checks. The core integration gate runs
the scheduler and worker in `background` with News web, the Go domain,
isolated PostgreSQL roles and synthetic providers.

The standalone scheduler health command is `scheduler healthcheck`. `/healthz` checks process
liveness; `/readyz` additionally checks schema/DB readiness and loop freshness.
An open port or a successful acceptance receipt alone is not execution acceptance.

See the [October verification record](archive/2026/releases/scheduler-verification.md) for historical measurements.
