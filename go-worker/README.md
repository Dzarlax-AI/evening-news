# Go job worker

The Go worker is the sole durable-queue owner. It holds the shared PostgreSQL
worker lease while claiming and finishing jobs. The Go execution component
accepts fixed attempts and orchestrates News operations under that lease.

## Supported executor topology

Run one Go execution instance and one private Go domain instance per schema.
In the combined profile, `JOB_EXECUTOR_URL` points to execution in `background`
and `DOMAIN_SERVICE_URL` points to `news-domain` in `executor`. Each instance
holds a dedicated PostgreSQL session advisory lock, fails startup if another
instance owns it, and stops accepting work if that lock connection is lost.
Each URL must resolve directly to its singleton. Do not put a load
balancer in front of multiple executor instances or run overlapping rolling
replacements. Replace/restart the process in place so a changed instance ID
means the previous process has exited before Go recovers its receipts.

The singleton guards are separate from the worker lease and selected-retry
coordination lock. Only the worker claims jobs and writes worker status.

## Local validation

The worker ships in the `background` target of [the core Dockerfile](../docker/Dockerfile). Run these checks in this module.

```sh
go test ./...
go test -race ./...
go vet ./...
```

The PostgreSQL store tests run only when `TEST_DATABASE_URL` points to a
loopback PostgreSQL instance. They create and remove a uniquely named schema.
