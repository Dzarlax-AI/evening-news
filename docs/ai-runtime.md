# AI runtime

The Go domain calls [airuntime](../go-domain/airuntime/) in process for article
analysis, summaries, digest preparation and Telegram service tests. The private
callback boundary validates the active execution attempt. Provider work shares
admission, cancellation and the domain database pool. Keep network calls outside
write transactions and preserve usage and delivery receipts.

Configure the active provider and models through setup or admin settings.
There is no automatic cross-provider failover. Reconcile uncertain delivery
before retrying. See [upgrading](upgrading.md) for retired settings and the
[archived child protocol](archive/2026/python-retirement/ai-runtime.md) for historical context.
