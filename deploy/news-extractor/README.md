# Go extraction service

News calls the Go extraction service over its private authenticated HTTP API.
Both managed and development installations default to HTTP-only extraction.
Browser-enabled installations use the separately configured native service and
egress infrastructure. See [upgrade notes](../../docs/upgrading.md) before replacing old overlays.

Use the [native worker guide](../../docs/go-cloak-native-worker.md) for browser-enabled deployment details. Keep the extractor private: it has no public port or public route and requires its bearer token. Configure its endpoint and token in the News app and its service token in the extractor. Never place credentials in rendered Compose output or reports.

## Local checks

Build the image from the repository root using `docker/Dockerfile.extractor`, with `go/` as the build context. The Dockerfile performs module verification and builds the Go service. The image health check uses the service's built-in health command. For local Compose, set the required News, scheduler, and extractor credentials in the shell or an ignored env file, then run:

```bash
docker compose --project-directory . -f deploy/compose/development.yml config --quiet
docker compose --project-directory . -f deploy/compose/development.yml up --build
```

The development stack runs collection, scheduling and durable job execution inside `background`, with separate News and scheduler databases. The development overlay can be added with `-f deploy/compose/development.override.yml`.
