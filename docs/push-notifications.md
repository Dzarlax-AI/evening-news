# Digest and story push notifications

Managed installations can opt in to two kinds of notifications: digest
availability for `ru` and `sr-Latn`, and updates for stories the user follows.
The server owns the `com.dzarlax.NewsFeed` APNs topic. Sandbox and production
routing are separate. Android uses one Firebase project over FCM HTTP v1.
Existing editions are not scanned or backfilled when the
feature is enabled, and following a story does not push news that was already
there.

## Installation API

All public operations require HTTPS in public deployments and a device-only
32-byte random capability, encoded as 43-character unpadded base64url, in
`Authorization: Bearer …`. The client persists its random UUID and capability
before its first request. There is no installation enumeration endpoint.

| Method and path | Strict JSON body | Success |
| --- | --- | --- |
| `POST /api/public/push/installations` | `installation_id`, `device_token`, `locale`, `environment`, optional `digest` and `platform` | 202 pending; 200 unchanged registration |
| `PUT /api/public/push/installations/{id}` | `expected_version`, `device_token`, `locale`, `environment`, optional `digest` and `platform` | 200 current state |
| `POST /api/public/push/installations/{id}/activate` | `subscription_version`, `nonce` | 200 active |
| `DELETE /api/public/push/installations/{id}` | Empty body | 204 |
| `PUT /api/public/push/installations/{id}/stories/{key}` | Empty body | 200 `{"key":…}` with the live key; 404 unknown story; 409 limit of 200 follows or disabled installation |
| `DELETE /api/public/push/installations/{id}/stories/{key}` | Empty body | 204, also when the key is not followed |
| `GET /api/public/push/installations/{id}/stories` | No body | 200 `{"keys":[…]}` |

Tokens use lowercase hexadecimal and may contain up to 512 decoded bytes.
On registration and updates, omitted `platform` or `"ios"` selects APNs. Android
must send `"platform":"android"` on both POST and PUT, with the exact UTF-8
bytes of the FCM registration token encoded as lowercase hex. A platform
mismatch on an authenticated installation returns 409. Keep the installation
UUID and capability across token rotation and PUT the new token.
Android requires `"environment":"production"` on POST and PUT. Android
sandbox requests return 400. APNs accepts both `sandbox` and `production`.
The request body limit remains 4096 bytes. Locales are `ru` and `sr-Latn`.
Requests reject unknown, duplicate and null fields and oversized bodies.
Responses expose only `installation_id`, `state`, `subscription_version` and,
for pending verification, the actual `expires_at`. An authenticated 409 includes
that safe state for reconciliation. Invalid capabilities do not expose state.

`digest` is optional on POST and PUT. Absent keeps the stored value; a new
installation defaults to `true`. `false` disables digest pushes for that
installation but keeps story pushes. A digest-only change needs no new challenge
and keeps the subscription version. Creating an installation still needs the
challenge.

Story keys are positive decimal int64 values: no sign, no leading zeros, at most
19 digits. Anything else returns 400, as does a non-empty body on a story route.
A key retired by a rebuild resolves through the active edition's aliases: PUT
stores and returns the live key, DELETE accepts either form (the request key,
the live key and every alias of it in the active edition), and a stored alias
follow is rewritten to the live key by a repeated PUT. DELETE also cancels the
installation's queued (`pending`, `retry_wait`) story pushes for that story. GET
returns the stored keys, which may still be an alias until the next scan rewrites
it; clients should resolve them through the stories API `key` and `aliases`. Follow requests are accepted in any state except `disabled`; only active
installations receive pushes. Unknown installations and wrong capabilities both
return 401. Story routes have their own per-IP and per-installation buckets
(600 requests per hour each), separate from registration limits, and return 429
when exhausted.

A registration becomes active only after the app returns the nonce sent to its
claimed token through an APNs background challenge or FCM data message. The app must match its own
pending installation and expected version. A valid issued nonce is proof even
if the provider acknowledgement is still in flight or was lost. Verification
expires after ten minutes. Provider acceptance alone never activates ownership.

Token or environment changes require another challenge. An active locale-only
change retains ownership, increments the subscription version, rebinds token
encryption to that version, and cancels unsent work for the old version. Disabling
erases routing data and cancels unsent work. In-flight requests cannot be recalled.
Durable IP, installation and token limits also count rejected attempts; stored
address buckets contain keyed hashes rather than raw addresses.

## Events and delivery

Both Russian and Serbian edition persistence insert a readiness event in the
same transaction as the new immutable edition. The first edition for each
date/locale is pinned. Activation, version changes and event insertion share
an ordering lock. Fanout uses a durable cursor and bounded subscriber batches;
only an active installation with `digest` set, a matching subscription version
that predates readiness, is eligible.

Normal delivery is deduplicated by installation/date/locale and by provider, token,
environment/date/locale. A delivery has a fixed expiry derived from readiness;
retries do not extend its lifetime. Work is marked `sending` with a lease before
external I/O. APNs 429/5xx responses have bounded retries and a stable
request ID. A lost response or expired sending lease becomes `unknown` and is
not blindly replayed. HTTP 200 means `accepted`, not proof that a device displayed
the notification. A late response cannot invalidate a rotated token.

The guarded domain process runs one bounded pass per provider on independent
timers. Each has its own fanout cursor on the same readiness event, story scan
cursor and claim budget. Both use the same tables and leases. A disabled sender
or missing credential leaves work unclaimed. With its switch on, APNs still
runs digest fanout and story scans during a credential outage. FCM requires a
configured sender for both. Re-enabling a sender can release unexpired queued
work and accumulated story updates, with story limits measured from delivery
creation time.

I/O runs after commit. Provider
failures do not roll back editions or Telegram. Provider endpoints are fixed,
and connections and authorization are reused per credential revision.

## Android delivery

All FCM `data` values are strings. Read `data.type` to choose the handler.
Create the two Android channels before
registering. Handle navigation from both notification taps and foreground
delivery. Parse story keys directly as positive 64-bit integers.

| Message type | Additional data | Android notification |
| --- | --- | --- |
| `installation_challenge` | `installation_id`, `subscription_version`, `nonce` | Data only, no visible notification |
| `digest_ready` | `version="1"`, `edition_id`, `date`, `locale`, optional `test="true"` | Channel `digests`, tag `digest-YYYYMMDD-<locale>` (canaries add a `test-` prefix) |
| `story_update` | `version="1"`, `key`, `locale` | Channel `stories`, tag `story-<key>-<locale>` |

The client verifies the challenge against its pending UUID and version, then
POSTs the nonce with a **numeric** subscription version to the usual activation
route. FCM alerts use the same localized title, body and resolved live key as
APNs. TTL uses the remaining queue lifetime. Repeated alerts with a matching
tag replace each other.

FCM 404 with structured `UNREGISTERED` and 400 with a token-specific
`INVALID_ARGUMENT` invalidate only the matching installation version. Generic
404, malformed payloads and ambiguous 400 errors reject the message without
invalidating the token. A 403 with a structured FCM `SENDER_ID_MISMATCH`
rejects only that delivery or challenge. The installation remains registered.
Other 401/403 responses evict authorization and pause FCM for at least a minute.
Check the service account, project and send permission. HTTP 429, 500 and 503
use bounded retries with numeric or HTTP-date `Retry-After`. A failed OAuth
exchange precedes submission and can retry safely, including on 502 and 504.
A lost response or HTTP 502/504 from `messages:send` becomes `unknown` and
is never automatically replayed. Re-registering on Android cannot override a retry
deadline or replay an unknown proof, but a delivered nonce still works until
expiry.

## Story follows

A follow is a row in `push_story_follows`, keyed by installation and live story
key. At follow time it records the active edition revision and that edition's
highest assignment `seq` as the watermark. Only news above the watermark can
produce a push.

Each provider scans at most once a minute. A scan handles at
most 200 follows per pass with a keyset cursor, so a large set of quiet follows
cannot starve the rest. Scanning requires `push_cutover.story_enabled` and
the provider switch. FCM also requires a configured sender. Each follow is checked in its
own transaction under the same lock as fanout. Only follows of `active` installations are checked, and
only when the last notification is empty or more than an hour old.

Visible news follow the site's rules: processed, not advertising, with a
non-empty title, in a story that is not excluded. For `sr-Latn` the item also
needs a completed Serbian localization with a non-empty title and summary.

A Serbian item that is invisible only because its translation is not ready, and
whose assignment became ready less than 2 hours ago, is a pending gap. The scan
counts only visible items below the first pending gap and moves the watermark to
just below it; later items wait for the next scan, so a late translation is
announced and nothing is counted twice. A gap older than 2 hours stops blocking
and the untranslated item is skipped. Russian has no such wait.

- Revision changed: the scan moves the watermark to the new edition's highest
  `seq` and sends nothing. A rebuild never causes a push.
- Alias: a key retired by a rebuild is rewritten to the live key. If the
  installation already follows the live key, the alias row is dropped.
- New visible news: one `story` delivery with the number of those items, then
  the watermark moves to the highest `seq` seen (below any pending gap) and
  `notified_at` is set. Without visible news nothing changes.
- Cooldown: a story delivery for the same provider, token, environment and
  story created within the last hour suppresses a new one without moving the watermark. This
  holds across unfollow and re-follow.
- Cap: at most 6 story deliveries per provider/token/environment in any rolling
  24 hours (any state counts). Over the cap no delivery is created and the watermark stays, so
  the news go out in one later push.

The delivery expires 6 hours after creation; retries do not extend it. Story
pushes do not depend on `digest`. The text is built at send time:

- Key: a stored alias is resolved to the live key of the active edition at send
  time; the payload `key`, `thread-id` and collapse ID use the live key.
- Title: the story name for the locale from `story_names`, otherwise the title
  of the story's root article (Serbian title for `sr-Latn`). Truncated to 120
  characters with `…`.
- Body: for one new item, the latest visible item's title. For more, the body is
  `+N новостей · <latest>` (Russian plural forms) or `+N vesti · <latest>` for
  `sr-Latn`. Truncated to 180 characters with `…`. If the marshalled payload still
  exceeds 4096 bytes, the body is shortened further until it fits.
- If the story has no title, no visible news, or no active edition at send time,
  the delivery is rejected without calling the provider.

APNs payload

```json
{"aps":{"alert":{"title":"<title>","body":"<body>"},"sound":"default","thread-id":"story-<key>"},"type":"story_update","version":1,"key":<key>,"locale":"ru"}
```

The APNs collapse ID is `story-<key>-<locale>`, so a newer push replaces an
unread older one. Story deliveries use the same queue as digests: claim, lease,
retries, `unknown` handling and 410 token handling are shared.

Disabling an installation deletes its follows. Follows with no follow request and
no story push for 60 days are deleted by retention.

## Configuration and acceptance

Migration 043 (`043_fcm_push`) adds the provider to installations, challenges
and deliveries. Existing rows default to `apns`. It scopes digest uniqueness
by provider, adds independent FCM progress to readiness events, enables the
encrypted `fcm` credential type and defaults `push_cutover.fcm_enabled` to
false. The existing `sender_enabled` gate controls APNs only. The `enabled`
digest gate and `story_enabled` story gate remain shared. The migration takes
the push advisory lock and requests all required table locks with `NOWAIT`.
If a live transaction holds a conflicting lock, retry the migration after it drains.

Use authenticated `PUT /api/v1/credentials/fcm` with `expected_revision` and
a string `value` containing exactly these service-account JSON fields.

```json
{"project_id":"","client_email":"","private_key":""}
```

Supply an RSA PKCS#8 PEM key of at least 2048 bits. The domain uses the
encrypted credential store, with no environment fallback. No service-account
key belongs in the app or checkout. The sender exchanges a signed RS256 JWT
for a cached OAuth access token with the Firebase messaging scope.

### Rollout and rollback

1. Apply the migration and managed grants. Replace all domain workers with
   provider-aware binaries before the web upgrade or any Android registration.
   Leave FCM off and verify a normal iPhone digest and navigation.
2. Configure the credential. Limit Android registration to the pilot device
   during rollout. The FCM switch enables **all** eligible FCM work, including
   pending challenges and unexpired deliveries. If ordinary gates are live,
   use a pilot with `digest=false` and no follows. Enable FCM, confirm the
   challenge, send one exact-edition canary and check the notification tap.
3. Verify a story update and both locales before wider Android availability.
   Check receipt states, retries and APNs progress.
4. To stop Android sends, disable `fcm_enabled` and drain in-flight requests.
   Prefer a provider-aware rollback. **An older binary ignores provider and
   could send Android tokens to Apple.** Before starting one, stop Android
   registration, disable **both** `sender_enabled` and `fcm_enabled`, and
   drain all workers. Keep sending off until provider-aware code is restored.
   Preserve the schema, encrypted credentials, keys, subscriptions and receipts.

### Earlier migrations and APNs configuration

Migration 040 (`040_story_push`) is additive. It adds the `digest` column,
`push_story_follows`, the `story` delivery kind with `story_key` and
`story_count`, and `push_cutover.story_enabled`. Edition fields on
`push_deliveries` stay required for `digest` and `canary` by CHECK. Earlier
images keep working because they never create `story` rows. Apply the managed
grants in `go-tools/managedsetup/grants.sql`; only the domain role can access
follows, and the web role receives no push-table access.

Migration 021 creates domain-only tables and extends the encrypted credential
provider allowlist with `apns`. Apply the matching managed role grants before
starting the new domain binary. The web role receives neither push-table access
nor the credential encryption/signing key.

The authenticated credential API accepts provider `apns`, with a strict JSON
credential containing `key_id`, `team_id` and the P-256 PKCS#8 `private_key`.
Credential metadata reads never return that value. The credential is stored
through the existing authenticated encryption mechanism, without environment
fallback. Routing tokens and challenge nonces use separate installation/version
bindings under the managed encryption key.

`push_cutover.enabled` and `push_cutover.sender_enabled` both default to false.
The first controls creation of ordinary readiness events; the second controls
APNs sending. Configure credentials and verify signed client entitlement and
environment before enabling a controlled canary. With readiness still disabled,
the administrator-only `POST /api/v1/push/canary` accepts one active installation,
one exact existing edition and a UUID `idempotency_key`. Its private domain route
is `/internal/web/v1/push/canary`. It creates no readiness event and no historical
fanout. Repeating the same key observes the same request and does not requeue it.

`push_cutover.story_enabled` defaults to false. It stops both the story scan and
the claiming of queued story deliveries; queued rows stay and become eligible
again if the flag is turned on before they expire (6 hours). Follow requests are accepted regardless, so the app can sync its list early.

Rollout for story pushes: deploy with `story_enabled` false, confirm from a real
device that follow requests create `push_story_follows` rows, then enable the
flag and check the first story push on that device. Setting the flag back to
false stops new and queued story pushes; follows and delivery rows are kept.

After checking one real device notification and exact-issue navigation, enable
ordinary readiness delivery. Simulator injection only checks routing. Follow the rollback order above.
No App Store submission is part of this backend workflow.

## Retention

- Pending proof data expires after ten minutes, including unknown challenge outcomes.
- Inactive subscriptions are disabled and their routing data erased after 180 days.
- Story follows with no follow request and no story push for 60 days are deleted.
- Disabled tombstones and terminal delivery/deduplication receipts are retained for 30 days.
- Address rate buckets expire within two hours.

All cleanup passes are bounded. Unknown outcome records keep their outcome while
expired encrypted proof material is erased.

## Validation

Tests use isolated PostgreSQL, synthetic keys and fake APNs, OAuth and FCM
endpoints. Coverage includes strict public/private
forwarding, safe 409 reconciliation, ownership/version/nonce limits, transaction
rollback, RU/SR independence, no backfill, cursor fanout, shared-token deduplication,
rotation, 200/400/410/429/5xx/timeout outcomes, retry exhaustion, expired leases,
stale work, private canary and retention. Real device receipt is a separate release
acceptance check.

Apple references: [registration](https://developer.apple.com/documentation/usernotifications/registering-your-app-with-apns),
[provider authentication](https://developer.apple.com/documentation/usernotifications/establishing-a-token-based-connection-to-apns),
[sending requests](https://developer.apple.com/documentation/usernotifications/sending-notification-requests-to-apns).
