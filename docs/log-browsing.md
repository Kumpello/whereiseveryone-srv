# Browsing server and app logs

Build the operator CLI on the Docker host, or copy a matching binary to it:

```sh
go build -o app-cli ./cmd/cli
./app-cli logs list --since 2h --level warn
./app-cli logs view --since 24h
./app-cli logs follow --source server,app --format jsonl
```

The default sources are the `goserver` Docker container and MongoDB's `telemetry_events` collection. Commands run locally or through SSH; they do not add a public HTTP endpoint. The operator host needs the Docker CLI/access for container sources, a MongoDB reader configuration for app diagnostics, and **lnav 0.13+** on `PATH` for `logs view`. The application runtime container deliberately has neither the Docker socket nor these operator tools mounted into it.

Use `--config /private/reader.json` to supply the existing flat MongoDB configuration with a read-only database account. Snapshot commands need `find` privileges on `telemetry_events`; live app following also needs `changeStream` access. The MongoDB `read` role on the application database provides both. Browsing does not run migrations or write records. Server-only and offline commands do not load MongoDB configuration or require JWT secrets.

## Commands and filters

```sh
./app-cli logs list --source app --type fatal,error --app-version 0.9 --since 24h
./app-cli logs list --source app --type battery --tracking-mode background --since 24h
./app-cli logs list --source server --status 500 --contains timeout
./app-cli logs list --request-id example-request-id --source server --since 24h
./app-cli logs show EVENT_UUID --source app --user-id ACCOUNT_OBJECT_ID --since 24h
./app-cli logs export --since 24h --limit 2000 --format jsonl
```

`list` defaults to a compact table; `show` defaults to full JSON details; `export` defaults to JSONL (one JSON object per line). Tables shorten long messages and remove terminal control characters. JSON/JSONL retain full stack traces and battery measurements. Redirect export output to a private file when needed; exports can contain account IDs and operational details.

Filters include `--source`, minimum `--level`, `--type`, `--component`, `--user-id`, `--app-version`, `--tracking-mode`, `--request-id`, `--event-id`, `--status`, and case-insensitive `--contains` matching messages/error details. Filters require the relevant field to exist: for example, selecting an app version excludes server entries. App UUIDs are account-scoped, so combine `show` with `--user-id` when necessary.

`--since` defaults to `1h`. Since/until accept a duration ago (`2h`, `30m`, `720h`) or an RFC3339 timestamp. Snapshots default to 200 newest entries across all selected sources; `--limit` allows 1–2000 rows. All dates in the terminal/export are UTC. For app diagnostics, the primary `time` is the server's receipt time. The original phone clock remains in `occurred_at`, so delayed uploads appear in the current arrival timeline without pretending they happened just now.

## Interactive lnav preview

`logs view` opens a bounded snapshot with the bundled format, showing source, severity, event type, component, and message together. Use `/` to search, `n`/`N` for matches, `p` for the pretty-print view, `?` for help, and `q` to quit. SQL queries can inspect fields and group repeated errors:

```sql
SELECT source, log_level, count(*) FROM whereiseveryone GROUP BY source, log_level;
```

Enter SQL using `;`. lnav's table is named `whereiseveryone`. The CLI creates a mode-0700 temporary directory, mode-0600 snapshot/format files, and an isolated lnav configuration. It removes that directory when the viewer exits normally or the command is cancelled. `view` is a snapshot; use `follow` for continuing arrivals.

Try the supplied examples without Docker or MongoDB:

```sh
./app-cli logs view --offline --file host=internal/logview/testdata/example.jsonl --since 2026-11-11T00:00:00Z
./app-cli logs list --offline --file host=internal/logview/testdata/example.jsonl --source app --since 2026-11-11T00:00:00Z
```

## Additional sources and live following

```sh
./app-cli logs list --source server --container server=another-api-container
./app-cli logs view --container proxy=caddy --container database=mongodb --since 2h
./app-cli logs view --file proxy=/var/log/caddy/access.json --since 2h
./app-cli logs follow --offline --source host --file host=/var/log/my-service.jsonl
```

Repeat `--container source=name` or `--file source=path` to add inputs. Source names are `server`, `app`, `proxy`, `database`, and `host`. An explicit server/app mapping replaces that source's implicit default. `all` includes all configured sources plus the default server/app inputs. `--offline` disables implicit inputs entirely, which is useful for previously exported combined files. Exports preserve their source labels; `--source` filters entries inside them.

The parser supports Logrus JSON and historical text logs, Caddy JSON, MongoDB structured JSON, Docker timestamp prefixes, and plain text. Untimestamped file lines use file modification time and carry `inferred_time: true` (shown with `~` in snapshot tables). Supply timestamped JSON for accurate timelines.

File snapshots examine at most the last 32 MiB and the last `--scan-limit` physical lines (default 10,000, maximum 100,000). Docker uses its equivalent physical tail limit. Filters apply within that window; older matches may be excluded. File truncation warnings explain how to widen the line window; Docker searches should use a larger `--scan-limit` or an exported archive when investigating older incidents. A single line is limited to 64 KiB. App queries use indexed receipt-time ranges and a result limit. No browser command loads the entire telemetry collection into memory.

`follow` emits source arrivals in observed order; its startup histories can interleave across sources. It follows Docker streams and complete appended file lines, detecting replacement and truncation when observed. Docker follows its selected container instance: when that stream ends, the CLI reports it and exits so the operator can reconnect after a restart/replacement. File rotation is best effort; copying/truncating and immediately regrowing beyond the old offset between polling intervals, or replacing a file before its final writes are read, can lose lines. App following opens a MongoDB change stream before its bounded snapshot, deduplicates overlapping snapshot entries, and receives late arrivals even when their receipt timestamp precedes the last displayed entry. The driver resumes transient change-stream interruptions when possible; unrecoverable source failures stop the command with an error. Ctrl-C cancels readers and closes database connections.

## Server logging and retention

New server/CLI logs use JSON with RFC3339 timestamps in UTC. HTTP 5xx requests are logged at error level; 4xx requests at warning level; successful requests at info level. Authenticated requests include the authoritative account ID and the existing correlation ID, never the bearer token. Startup and dependency errors remain available through container output even when MongoDB is unavailable.

Compose explicitly uses Docker's rotating `local` driver for the API and MongoDB, with five 10 MiB files per container (compression/driver overhead can change actual disk usage). This is a size budget, not a guaranteed number of days. Applying new logging settings requires recreating the affected containers; preserve the MongoDB data volume. Old container logs are not copied by this change. App diagnostics keep the existing 30-day MongoDB TTL retention. The viewer can only show history retained by each source.

Server request-ID lookup works today. Uploaded app events currently have no correlation-ID field, so the viewer cannot automatically connect an app event to one exact API request. Account, component, and time filters provide context. Adding exact app-to-server linking requires a separately versioned telemetry contract and app-side capture of `X-Request-ID`; raw request/response bodies or credentials must not be used as substitutes.

## Telemetry index migration 2

Migration 2 adds `telemetry_received_v2` on `(received_at DESC, _id DESC)` and `telemetry_user_received_v2` on `(user_id ASC, received_at DESC, _id DESC)`. Record shapes and their `schema_version: 1` remain unchanged. Existing migration-1 unique/TTL indexes are preserved. No backfill, collection deletion, or incompatible index replacement is performed.

Deployment order: back up using the normal deployment process; run the new privileged `mongoIndexes` CLI command (or let new server startup apply the indexes); then use the reader CLI. The migration is additive, idempotent, and safe to rerun after interruption. Creating the indexes requires normal MongoDB index privileges and enough capacity for the index build. The read-only CLI never creates them. Regression tests upgrade representative v1 records, repeat initialization, and verify records are unchanged.

Rollback: the previous server can continue using the original indexes and schema-1 events while both new indexes remain. Rolling back the binary does not restore removed/rotated container logs or expired TTL events. Dropping the optional query indexes is unnecessary for rollback and should only be considered separately after confirming no readers depend on them.

This work has not deployed changes or inspected production dashboards. Routes, methods, authentication, request-body limits, and client requirements are unchanged. The Cloudflare/Hetzner/Caddy protection recheck required by AGENTS.md remains incomplete and must be completed before production rollout, including public-flow and direct-origin/SSH checks after deployment.
