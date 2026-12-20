# Scheduler verification, October 2026

Pre-release local verification on October 23, 2026:

- Python regression suite against isolated PostgreSQL 16: 1,261 passed, five
  explicit real-browser/network checks skipped, and 22 subtests passed.
- Go unit and PostgreSQL integration tests passed with the race detector;
  `go vet` and Linux amd64 / macOS ARM64 cross-compilation passed.
- Combined internal-network Docker gate: all 46 checks passed, including real
  command acceptance/execution, a second opaque consumer, lost receipts,
  full-queue 503/retry, separate role permissions, and one deliberate restart
  each of scheduler, web, and worker. No OOM or automatic restarts; cleanup passed.
  Both runtime source hashes matched the checkout.
- Independent review findings were corrected and reviewed again. PR/CI checks
  are recorded separately against the submitted commit.

The isolated acceptance checks use synthetic workloads. They do not establish
production memory savings, throughput, public-route access policy, or production
migration safety. The five skipped checks require a separate real-browser/network
opt-in. Receipt storage is intentionally capped and has no automatic purge;
monitor capacity during operation.

Production deployment and first scheduled execution were verified on October 23,
2026. The release record lists immutable app/scheduler digests, imported due-time
verification, access checks, first natural delivery, and observed restart/OOM state.
Those checks establish the recorded deployment path only; resource snapshots are
point-in-time observations rather than peak measurements.

Synthetic Docker resource snapshots (MiB; CPU percent in parentheses):

| Process | Slow target in flight | News queue at capacity | Final |
|---|---:|---:|---:|
| Scheduler | 6.62 (0.75%) | 7.24 (1.11%) | 7.37 (1.03%) |
| News web | 101.30 (0.25%) | 101.80 (0.25%) | 96.45 (0.23%) |
| News worker | 81.93 (0.66%) | 82.65 (0.00%) | 76.75 (0.71%) |
| PostgreSQL | 97.97 (0.81%) | 101.40 (1.12%) | 92.16 (1.28%) |
| Fake consumers/providers | 13.11 (0.05%) | 12.86 (0.04%) | 12.04 (0.05%) |
| Total | 300.93 (2.52%) | 305.95 (2.52%) | 284.77 (3.30%) |

The scheduler used 5.39 MiB before dispatch; that idle sample was captured
before starting the worker, so its 203.19 MiB total is not comparable with the
full five-process samples. These are point-in-time observations from a small
synthetic workload, not peak measurements or production sizing evidence.
The capacity check observed 32 queued jobs and one running job with a live
worker heartbeat; no worker pause or runtime timeout changes were needed.
