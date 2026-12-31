# Transactional outbox

Create `outbox.New(db, dialect, scope, protector)`, call `store.Migrate(ctx)` as
an explicit deployment step, and supply `app.Options.Outbox` alongside the same
`Database`, `DatabaseDialect`, and configured `Queue`. An enabled persistent
keyring is required. Construction performs no SQL and starts no goroutines.
PostgreSQL, MySQL and SQLite are supported. No queue-driver changes are needed.

Inside `database.WithTx`, use only its supplied executor for business writes and
`application.DispatchTx(ctx, tx, name, data, config)`. Plugin and job scopes expose
the same method in their own namespace. Pools and connections are rejected: the
executor must be a live `*sql.Tx` targeting the store's database. Go cannot verify
which pool created an arbitrary transaction, so using another database is a caller
error. Propagate recording errors out of the callback. The returned message ID
is provisional until the business transaction commits. A commit error may itself
have an unknown outcome; do not automatically rerun the business transaction.

The business change and encrypted delivery intent commit or roll back together.
No queue I/O occurs in this path. Immediate `Dispatch` continues to enqueue
directly. `Delay` starts at actual queue submission, not intent creation.

Run `application.RelayOutbox(ctx, options)` in a caller-owned goroutine or a
separate worker process with the same store scope, keyring and queue destination.
Cancel its context and wait for its return before application shutdown or closing
the database/queue. Consumers each claim at most one record. Defaults are one
consumer, one-second idle polling, a ten-second publish timeout, five-second
storage timeouts, and a thirty-second lease. Custom leases must exceed the publish
budget plus twice the storage budget. Queue implementations must honor context.

Claims use short transactions and database time. Queue publishing holds no SQL
transaction open. Expired claims can be recovered by another relay; settlement
checks the token and unexpired lease. Temporary and uncertain failures retry with
exponential backoff from one second to five minutes, without an attempt limit.
Corrupt/unsupported intents, missing keys and definite invalid-message rejections
become `blocked`. After repair (including restoring keys and restarting with a
new immutable protector), use `store.Retry(ctx, id)`. No records are dropped for
exhausting a retry budget.

## Delivery guarantees

The relay preserves the original message ID, routing, payload encoding, delay,
visibility and propagation metadata. It marks records `sent` on acknowledged
acceptance or the exact single-message `ErrAlreadyExists` rejection. That error
means the driver still retains this ID; the relay owns its generated IDs and
never changes their contents. Never manually reuse those IDs for unrelated work.

Queue acceptance and SQL settlement cannot commit atomically. Crashing between
them can resend a message. Drivers need not remember IDs after permanent removal,
so a consumed message may execute again after retry. Handlers must deduplicate
business effects using a durable business key or the logical message ID. A sent
record means queue acceptance, not successful handler execution. There is no
ordering or exactly-once guarantee. Job retries/dead-lettering remain separate.

## Encryption and operations

The whole intent, including routing, payload and Extra, is serialized and encrypted
with the existing AES-256-GCM protector in a separate authenticated intent domain.
Application scope and stable ID are authenticated. Job payload encryption still
follows the job's policy inside that envelope. At queue handoff, only that existing
job payload policy applies: Extra and routing may be visible to the queue.
SQL IDs, scope, state, attempts, timing and key IDs remain visible.

Keep old keys while pending, leased, blocked, or restorable backup records need
them, as well as any encrypted queued/dead-lettered jobs. Changing the active key
does not rewrite existing snapshots. Missing keys never cause plaintext fallback.
Diagnostics expose fixed classifications rather than SQL parameters or message
contents; application code and custom callbacks remain responsible for their logs.

`Lookup` returns a record's state, attempt count and safe reason. `Stats` reports
pending, leased, blocked and sent counts plus the oldest unsent creation time.
Monitor oldest backlog age, blocked counts and relay failures. Inspect blocked IDs
with a scope-filtered metadata query; do not export the `intent` column into logs.
`PruneSent(ctx, before, limit)` deletes only acknowledged records in bounded
batches. Schedule explicit cleanup (for example, retaining seven days); pending,
leased and blocked records are never eligible. There is no automatic cleanup.

See the compiling example in `examples/transactional-outbox`. Supply a persistent
Base64-encoded 32-byte `APP_KEY`; its memory queue is demonstration-only and not durable.
Production delivery durability depends on SQL and queue persistence settings.

Run `make fmt`, `make test`, `make lint`, and
`go test -race -count=1 -timeout=5m ./...`. Set `POSTGRES_DSN` and `MYSQL_DSN` using
the root README's test-service configuration to run `TestLiveOutbox` alongside
SQLite tests. Live tests use unique scopes and clean up only their own rows.

## Inspect, production telemetry, and console

`DispatchTx` emits `recording` and `recorded_uncommitted` observations. Completion
means insertion inside the caller's transaction, even when that transaction later
rolls back. No commit or enqueue event is inferred from insertion success.

`RelayOutbox` emits detached notifications for each claim, acceptance and confirmed
settlement. `accepted` means queue acknowledgement; `sent`, `retry_scheduled`, and
`blocked` require a successful SQL state transition. Lost leases and failed
settlements emit failure observations instead. Inspect's Outbox category links
these stages with existing job deliveries using the stable message ID. Attempt
activities are distinct, including corrupt or unreadable records. Inspect remains
read-only. Observer failures cannot change delivery results.

The optional relay Observer and existing ErrorHandler run concurrently and must
return promptly. App-managed relays publish events and log safe contextual failure
metadata; custom callbacks retain responsibility for their own logging. Production
instrumentation records recording, relay and publish operations without putting
message IDs in metric labels. The telemetry adapter's ObserveOutbox callback adds
bounded backlog/age collection, and its Close releases the registration.

Console operations use the configured store only:

```
hypercube outbox relay --concurrency 2
hypercube outbox status --json
hypercube outbox status --id MESSAGE_ID
hypercube outbox retry MESSAGE_ID
hypercube outbox prune --older-than 168h --limit 256 --force
```

Status, retry and prune do not run plugin Boot hooks. Relay boots the application
and joins its consumers before normal console resource cleanup. Configure a
positive `--timeout` for bounded administrative execution. Schema creation remains
an explicit infrastructure migration. The separate `worker` command consumes jobs;
it does not start the relay.

## Application master keys and re-encryption

Generated applications use `APP_KEY` and `APP_PREVIOUS_KEYS`, deriving separate
`outbox-intent` and `job-payload` protectors. Construct these with `config.AppKeys`,
`Ring.Derive` and `payload.FromKeys`; do not reuse the raw master or one purpose's
key for another purpose. Explicit low-level keyring injection remains available.

`hypercube outbox reencrypt --dry-run` authenticates retained snapshots and reports
proposed changes. Omit `--dry-run` to commit updates. `--batch-size` defaults to
100 (maximum 1000), and `--timeout` defaults to two minutes. A fixed numeric upper
boundary and bounded batches keep the pass finite; rerun after concurrent changes.

The pass rewrites both the retained envelope and nested encrypted job payloads.
It preserves message identity and all delivery state. Leased records and CAS
conflicts are skipped and produce an incomplete-rotation error. Reports count
confirmed commits (or proposed changes for dry runs), never plaintext. Commands
start no workers, perform no migrations and leave unrelated scopes untouched.
Already published queue messages and backups still need their old keys.

Key-maintenance reports separate confirmed `Updated` changes from dry-run
`WouldUpdate` candidates. `Skipped` leased or concurrently changed rows require
another pass before retiring a key.
