# Native Go browser worker

HTTP-only installations do not require a browser. The optional native profile
uses the [private extraction service](extractor-service.md), a separately
managed browser and a restricted egress gateway. Keep CDP and extraction ports
private. See [shared browser isolation](../deploy/news-extractor/shared-browser-isolation.md)
and the [release and rollback procedure](../deploy/news-extractor/HANDOFF.md).

## Native transport and ownership

`go/transport/native_browser.go` controls the configured Cloak over CDP. Origin
requests, TLS, cookies, JavaScript and response bodies stay in the browser. It
does not issue Go HTTP origin fetches, fulfill responses, or override browser UA,
client hints or viewport. The gateway in `go/egress/` authenticates CONNECT,
validates every destination and pins the selected public IP, then relays opaque
TLS without a MITM certificate. Its exact test-only allowlist is not a wire field.

Each job owns a disposable context and target. Cleanup stops loading and disposes
the owned context atomically, then verifies that context and its targets are
absent. It does not close foreign targets or the global browser. Cleanup has its
own bounded context after caller cancellation. Unknown ownership taints readiness
and prevents further jobs. Discovery failure invalidates readiness; browser
generation replacement requires explicit recovery rather than silent adoption.

An owned `Inspector.targetCrashed` fails that job with empty output and a
non-retryable `native_browser_target_crashed` result. The worker may serve a
later independent job only after pending work is canceled and joined, a
same-connection `Browser.getVersion` ordering barrier completes within 500 ms of
the existing five-second cleanup deadline, the owned context is disposed and
both context/target absence receipts pass, the original CDP connection remains
live, and a bounded health check confirms the unchanged browser generation.
The extractor does not replay the crashed invocation. The application may schedule
a later attempt through its existing bounded durable queue. Unknown ownership, detach, disconnect,
overflow, generation change, or any cleanup/health-check failure remains
terminal and taints readiness.

Main-document status is correlated with the main frame, rather than any iframe
Document event. Proxy credentials are supplied only for the configured proxy
challenge; origin authentication is canceled. DOM transfer, concurrent admission,
total requests/auth challenges and cleanup are bounded. Unsupported child
targets/downloads/WebSockets produce typed failures. CDP filters are defense in
depth, not proof that a network handshake cannot occur.

## Verification

Use the [Go fixture harness](../go-tools/cmd/cloak-fixture/) in an isolated
environment. Check cancellation, overload, denied destinations, owned-target
cleanup, crash isolation and recovery after a generation change. Confirm the
next independent job succeeds and neighboring clients remain unaffected.
Never clear a failed job by restarting a shared browser.

The [2026 campaign diary](archive/2026/browser/go-cloak-native-worker.md) includes retired harnesses and historical measurements.
