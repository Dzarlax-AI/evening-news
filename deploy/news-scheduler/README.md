# News scheduler

The scheduler runs inside `background`. See the [operator guide](../../docs/go-scheduler.md) and [upgrade notes](../../docs/upgrading.md).

The scheduler stores schedules and dispatch/outbox state in its separate PostgreSQL database and `scheduler_service` schema. Its role must not access News tables. The News receiver accepts fixed commands into the durable job queue; the Go worker claims jobs and the private Go domain handles the corresponding domain operations.

The scheduler has no public route or published port. Private-network HTTP requires explicit opt-in, fixed target aliases and separate bearer tokens. Pause/resume uses the authenticated scheduler control API with its expected revision; changing an obsolete application scheduler flag does not pause durable dispatch. Pausing does not cancel already dispatched jobs. Wait for active leases and outbox state before maintenance; preserve schedule revisions and due instants.

Provisioning shared PostgreSQL roles or changing an installation's deployment mode requires explicit approval. Do not restart the database, change ownership, or broaden grants as part of a configuration cleanup. The default managed installer handles fresh local database/role provisioning automatically; external database setup follows the [configuration guide](../../docs/configuration.md).

The [dated release record](../../docs/archive/2026/releases/RELEASE_2026-10-23.md) is historical rollout evidence, not current installation instructions.
