# Upgrading a managed installation from PostgreSQL 17 to 18

This applies to the default managed profile (`docker-compose.managed.yml`, started with `make managed-up`) when the installation was created while the profile shipped PostgreSQL 17. Installations with an external database or the adopted profile manage their own PostgreSQL server and are not covered here.

## What changed

New installations run `postgres:18-alpine`. The PostgreSQL 18 image keeps its data directory in `/var/lib/postgresql/18/docker` and expects the volume at `/var/lib/postgresql`, so the profile now uses a new volume:

| Volume | Holds | Used by |
|---|---|---|
| `managed_pgcluster` | PostgreSQL 18 cluster (`18/docker`) | `postgres` service, all new installations |
| `managed_postgres` | PostgreSQL 17 cluster of older installations | only `postgres-legacy` during the upgrade, or the explicit PostgreSQL 17 pin |

PostgreSQL 18 cannot open a PostgreSQL 17 data directory. Nothing in the profile modifies, re-initialises or removes `managed_postgres`.

## What happens if you do nothing

After updating to this revision, `make managed-up` stops with:

```text
newsctl: this installation still stores its data in PostgreSQL 17 (volume managed_postgres); PostgreSQL 18 will not be provisioned over it. ...
```

The same check runs in the one-shot `migrate` service, so a plain `docker compose up` also stops before web, background or executor start. The PostgreSQL 18 container may already have created an empty cluster in `managed_pgcluster`; that is harmless and the upgrade accepts it. Your data stays in `managed_postgres`.

You then have two choices.

## Option A: upgrade now (recommended)

Requirements: Docker Compose v2 with `up --wait`, free disk space for a second copy of the database plus a temporary SQL dump of the same size, and a maintenance window (web, background and executor are stopped during the copy; the time depends on the article history).

1. Optional but recommended: take a recovery bundle first while still on PostgreSQL 17 (see [Backup before upgrading](#backup-before-upgrading)).
2. Run the upgrade:

   ```sh
   make managed-postgres-upgrade
   ```

   It performs these steps, each of which stops the target on error:

   1. `newsctl upgrade-postgres --check` validates the private installation state, confirms PostgreSQL 17 data in `managed_postgres`, and refuses if an upgrade was already recorded.
   2. Stops every service of the profile.
   3. Starts `postgres-legacy` (`postgres:17-alpine` on `managed_postgres`). This service refuses to start on an empty volume, so it can never create a new PostgreSQL 17 cluster.
   4. Starts `postgres` (PostgreSQL 18 on `managed_pgcluster`).
   5. `newsctl upgrade-postgres` in the setup container:
      - checks both server majors, that no News runtime role is connected to either server, that the PostgreSQL 17 data carries this installation's identity, and that the PostgreSQL 18 cluster is empty (only the default databases and the bootstrap owner);
      - dumps the whole PostgreSQL 17 cluster with the PostgreSQL 18 `pg_dumpall` (the PostgreSQL documentation recommends dumping with the newer major's client) into private temporary storage. Roles keep their password hashes, so runtime role files stay valid;
      - restores it into PostgreSQL 18 with `psql -v ON_ERROR_STOP=1`. The only statements removed from the dump are `CREATE ROLE` for roles the fresh cluster already has (its bootstrap owner); pg_dumpall's following `ALTER ROLE` still applies their attributes and password hashes;
      - compares the two clusters: every role with its attributes and password hash, the exact row count of every table in every database, and every sequence value; then runs `ANALYZE`;
      - only then writes `postgres-upgrade.json` to the setup volume.
   6. Stops `postgres-legacy`.

   Installations attached to a native browser stack start with an extra `-f "$NEWS_PRIVATE_DIR/news-native.override.yml"`. The upgrade itself only needs the base file; start the installation afterwards with the same files as before.

3. Start the installation on PostgreSQL 18:

   ```sh
   make managed-up
   ```

   `migrate` reports `Database provisioning already completed`. Check the admin page, sources and the next scheduled digest.

### If the upgrade fails

The PostgreSQL 17 volume is not changed by a failed run, and nothing is recorded, so `make managed-up` keeps refusing PostgreSQL 18. If the failure happened after the restore started, the PostgreSQL 18 cluster is partially filled and the next attempt refuses it as "not empty". Remove **only the new volume** and retry. Compose prefixes volume names with the project name (by default the checkout directory name); list them first:

```sh
docker volume ls --filter name=managed_
docker compose -f docker-compose.managed.yml stop postgres
docker compose -f docker-compose.managed.yml rm -f postgres
docker volume rm <project>_managed_pgcluster   # never <project>_managed_postgres
make managed-postgres-upgrade
```

To return to service on PostgreSQL 17 instead, use option B.

### Rolling back after a successful upgrade

The PostgreSQL 17 volume still holds the data as it was at upgrade time. To go back, stop the profile and start it with the PostgreSQL 17 pin from option B. Anything written on PostgreSQL 18 after the upgrade is not in that copy.

### Removing the PostgreSQL 17 volume

Keep `managed_postgres` until the installation has run normally on PostgreSQL 18 and you have a fresh recovery bundle taken on PostgreSQL 18. Then, as a separate deliberate step:

```sh
docker volume rm <project>_managed_postgres
```

## Option B: stay on PostgreSQL 17 for now

Start the profile with the pin file. It mounts `managed_postgres` exactly as before and keeps `postgres:17-alpine`. It requires Docker Compose 2.24.4 or newer (the file uses `!override`).

```sh
docker compose -f docker-compose.managed.yml -f docker-compose.managed.pg17.yml up --build -d
```

Use the same two `-f` options for every other command, for example `--profile setup run --rm setup setup-token`, `logs` or `down`, instead of the `make managed-*` shortcuts. Never use the pin file for a new installation. PostgreSQL 17 receives upstream fixes until November 2029, but the project's CI only tests PostgreSQL 18, so plan the upgrade.

## Backup before upgrading

For HTTP-only local installations, the encrypted `newsctl backup` bundle works on both majors (the executor image ships PostgreSQL 17 and 18 clients and picks the one matching the server). On PostgreSQL 17 it must run with the pin file, with web, background and executor stopped:

```sh
docker compose -f docker-compose.managed.yml -f docker-compose.managed.pg17.yml stop web background executor
docker compose -f docker-compose.managed.yml -f docker-compose.managed.pg17.yml --profile setup run --rm \
  -v "$PWD/backups:/backup" setup backup --output /backup/news-before-pg18.bundle
```

A restore of such a bundle needs empty state volumes **and** an empty `managed_postgres`; it is a disaster-recovery path, not an upgrade path.

## Verification

`TestPostgresUpgradePostgresFixture` (`go-domain/cmd/newsctl`) provisions a complete installation on a disposable PostgreSQL 17 server, refuses PostgreSQL 18 provisioning and an upgrade with a connected runtime, upgrades into a disposable PostgreSQL 18 server, re-runs provisioning there, logs in with every runtime role and checks data and sequences. CI runs it in the `managed-recovery` job of `core-integration.yml`. `go-tools/managedsetup` unit tests cover the volume guards.
