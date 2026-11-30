# Mobile production diagnostics

Authenticated Android clients upload `POST /me/telemetry` using the existing bearer session. The body is `{"events":[...]}`, contains 1–10 events, and must fit the existing 16 KiB request limit. Unknown fields, malformed events, and mixed invalid batches are rejected before persistence. Successful uploads return 204 only after storage succeeds.

Each event has a client-generated UUID `event_id`, positive Unix-millisecond `occurred_at`, `type` (`battery`, `location`, `error`, or `fatal`), `app_version`, `tracking_mode`, and a safe component tag. Modes are `charging`, `car`, `foreground`, `background`, `background_stationary`, `background_walking`, `inactive`, and `unknown`. Optional failure details are bounded `message`, `error_type`, and `stack_trace`.

Clients must send fixed operation descriptions, exception class names, and bounded code stack frames. The Android client prefers frames in the application package. If none are identifiable, it retains up to 16 original frames, bounded to 2048 ASCII characters, so obfuscated application frames remain available for retracing; this fallback may include library and platform frames. Keep the matching release mapping file to retrace obfuscated frames. Throwable messages and cause chains, request/response bodies, credentials, coordinates, usernames, and user-entered text must not be uploaded. Server length limits do not substitute for client sanitization.

Battery events require `battery` with positive `duration_ms`, `start_level_percent` and `end_level_percent` in 0–100, and an explicit `charging` boolean. Nonnegative `start_charge_uah` and `end_charge_uah` are optional when supported by the device. Battery events cannot carry error details; error/fatal events cannot carry battery measurements. These intervals measure whole-device battery changes while a mode is active, not app-only energy consumption.

Location events require a `location` object with positive `duration_ms` and the explicit counts
`acquisitions`, `unsuccessful_acquisitions`, `latency_sample_count`, `accuracy_sample_count`,
`fixes_within_20_meters`, and `interval_sample_count`. Counts may be zero. A nonzero sample
count requires both its average and p95, named `average_acquisition_latency_ms` and
`p95_acquisition_latency_ms`, `average_accuracy_meters` and `p95_accuracy_meters`, or
`average_delivery_interval_ms` and `p95_delivery_interval_ms`. Omit each pair when its count is zero.
Report `gnss_active_ms`, `energy_consumed_nwh`, and `cpu_wake_lock_ms` only when measured.
Location events contain aggregate measurements and omit message, error, and battery fields.

## Retries and ownership

The server obtains `user_id` exclusively from the authenticated session. A unique `(user_id,event_id)` index makes UUID retries idempotent for each account. UUID letter case is normalized. Retry an unacknowledged batch with the same event IDs; retries never replace the original payload or extend its retention. A partial database failure may leave some events persisted, so retries must retain all original IDs.

Telemetry always uses MongoDB majority write concern, overriding connection defaults such as `w=0`. The store also rejects unacknowledged write results. Database failures return 500, so clients must retain their queued events and retry with the same IDs when confirmation fails or the database cannot reach a majority within the request deadline.

Clients must keep queued events partitioned by account and exclude telemetry-upload failures from automatic telemetry reporting to avoid recursive failures.

## Ingestion budget

Each server process accepts at most five telemetry batches per account in a fixed one-minute window, including invalid attempts. An exhausted budget returns 429 with `Retry-After` seconds; clients retain the same queued event IDs. Budgets use a mutex-protected map capped at 10,000 accounts, sweep expired entries, and reject new accounts when full without evicting active budgets.

This limiter is process-local, so aggregate capacity grows with server replicas and resets on restart. Recheck gateway rate rules before rollout for the intended replica count and production retention/storage budget.

## Schema migration 1

This feature introduces the separate `telemetry_events` collection with `schema_version: 1`. No existing user, session, location, friendship, or restore documents need a backfill.

Server startup applies the additive, idempotent version-1 index migration through `telemetry.MongoStore.EnsureIndexes`:

- `telemetry_user_event_v1`: unique `user_id,event_id`.
- `telemetry_expiry_v1`: TTL index on server-controlled `expires_at`, expiring at that timestamp.

The server assigns first `received_at` and `expires_at = received_at + 30 days`. Mongo TTL cleanup is asynchronous. Client timestamps do not control retention. Index initialization must succeed before the server starts serving requests. The application MongoDB account therefore needs collection/index creation privileges for this new collection.

Future persisted-field or incompatible-index changes require a new explicit migration, preserved-data upgrade tests, deployment order, and documented rollback limits, as required by AGENTS.md. Do not delete this collection or replace incompatible indexes automatically to make an upgrade succeed.

## Deployment prerequisite

The operator CLI can now browse uploaded diagnostics together with server logs. See [log browsing](log-browsing.md) for commands, lnav setup, retention limits, and the additive version-2 query-index migration. Existing event documents remain schema version 1.

## Record schema version 2

Version 2 adds the optional `location` payload and the two activity-specific background modes.
The server assigns version 2 only to events using these additions. It reads old records without
conversion. Existing indexes and retention apply to both versions. The additive write path needs
no migration job, backfill, or index changes.

Deploy the accepting server on every instance before distributing the mobile client. Older
servers reject a batch containing a new event type, mode, or field. If rolling back the server,
retain an accepting ingestion version until clients that send version-2 records have been
rolled back or stopped. Both versions can coexist in the collection.

This change has not been deployed. Before deployment, recheck the active Cloudflare API allowlist for authenticated `POST /me/telemetry`, JSON content type, and the unchanged 16 KiB limit, plus the other Cloudflare/Hetzner/Caddy requirements in AGENTS.md. Active dashboard and firewall rules were not inspected during local implementation, so that production protection recheck remains incomplete.

The local regression suite covers malformed/oversized requests, authentication and revoked sessions, authoritative account ownership, full-batch rejection, private store errors, and request deadlines. Set `MONGO_TEST_URI` to additionally run database retry, concurrent deduplication, index-migration repetition, retention-preservation, and write-acknowledgment tests, including database rejection when the connection defaults to `w=0`.
