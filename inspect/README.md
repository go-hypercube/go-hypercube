# Inspect

An opt-in developer workbench: categorized activity, invocation details, related
execution timelines, read-only JSON endpoints, and collection diagnostics. Assets
are embedded; there is no frontend runtime, external asset request, or exporter.
This is prunable, best-effort history, not an audit ledger or complete tracing.

## Install before application setup

1. Construct `inspect.New(inspect.Options{Redactor: yourRedactor})` before the app.
   The redactor is mandatory even with every preview disabled. It receives a
   cancellable context, field name and string and must remove application secrets.
   No universal policy can reliably redact arbitrary application errors and text.
2. Wrap dependencies before injecting them: `i.Cache(backend)`,
   `slog.New(i.Handler(handler))`, `i.Transport(transport)`, and
   `i.Driver(driver)` before `sql.Register` / `sql.Open`, or
   `sql.OpenDB(i.Connector(connector))`. Opened `*sql.DB` instances must be replaced.
   Driver plumbing uses pinned `github.com/ngrok/sqlmw` interceptors.
3. Create the app and call `i.Attach(app)` before `Setup`. The subscription is host
   owned and observes every namespace. It is joined during application shutdown.
4. Call `i.Mount(server, "/inspect", authorize)` before `Handler` or `Run`.
   `authorize func(*http.Request) bool` must check existing application credentials.
   Nil authorization is rejected. Every page, asset, unknown path and API request
   is checked. Development mode never grants access. Only GET/HEAD are supported.
5. Drain the server, shut down the application, then call `i.Close(ctx)` before
   closing borrowed resources. `Flush(ctx)` waits for current bus and collector
   admissions; it cannot recover notifications dropped before admission.

The [example](../examples/inspect) demonstrates ownership and explicit migration.
The workbench never sends captured data outside the host. Protect it with your
application's authentication and appropriate network/transport controls.

## Watchers and correlation

Requests establish an activity context before early middleware and route matching.
Metadata includes registered patterns, request IDs, rendered failures, status and
elapsed time, including 404s. Job attempts, scheduler callbacks and commands create
nested execution scopes without changing context cancellation or outcomes. Nested
cache, log, SQL and outbound calls inherit the root. Migrations, seeders, plugin and
application lifecycle, view rendering, dispatch, retry and confirmed job settlement
use existing typed events. Available panic stacks and errors are redacted and
linked through an errors entry. Missing starts/outcomes remain explicitly incomplete.

Dispatch entries and deliveries share existing message IDs, without modifying
queue payloads. Open a dispatch's message timeline to follow attempts across
processes sharing the same SQL application history. Requests link to dispatches
through their execution timeline. SQL numeric parent relationships are resolved as
parents arrive; public activity/message IDs support relationships across processes.

Companion modules supply typed adapters for their own events. Use
`inspect.Register[YourEvent](i, func(context.Context, YourEvent) inspect.Observation)`
for explicit custom conversion. Unknown events expose only concrete type and source;
they are never automatically serialized. `i.Record(ctx, Observation{...})` records
manual diagnostics using scalar strings. Set `Instant: true` for atomic events that
do not have separate start and terminal observations. Reuse `ID` for lifecycle stages.

Unwrapped clients are invisible. Contextless logging cannot inherit request values;
use `InfoContext`, `ErrorContext`, etc. Arbitrary slog objects and LogValuer values
are omitted; scalars and structured groups are captured. SQL observes Context methods
and BeginTx, prepared statements, commit/rollback, and row iteration errors; elapsed
query execution excludes subsequent row consumption. There is no ORM model watcher
because the framework has no ORM. Store operations, inspector routes, and event-bus
internal diagnostics carry `event.Suppress(ctx)` to prevent feedback loops.

## Content and redaction

All previews are off by default. `Options.Previews` independently enables headers,
HTTP bodies, SQL bindings, cache values, and mail/SMS content. Header credentials,
cookies and known secret fields are always excluded. Every retained string,
including errors, logs, SQL statements, titles and custom metadata, passes through
the supplied redactor before storage. Redactor errors, panics, exceeded deadlines,
and oversized redactor output discard the observation and increment safe counters.
Never log raw redactor or storage errors through an instrumented logger.

HTTP bodies are captured as consumed, at most 8 KiB. Capture never eagerly reads,
closes, retries or duplicates streams. Oversized/malformed JSON and unsupported
structured previews are omitted entirely, with a truncation marker. Complete JSON
and form fields are sanitized before application redaction. Plain text and HTML
require application-specific redaction. Cache values/bindings/content are bounded.
Arbitrary object serialization is not automatic. Captured text is rendered using
DOM text nodes. Optional HTML mail previews run in a sandbox without scripts,
forms or external resource access.

`Timeout` defaults to one second per redaction/storage operation;
`ShutdownTimeout` defaults to five seconds. Callbacks and stores must cooperate with
cancellation. Go cannot terminate callbacks that ignore contexts: a failed Close
can leave that owned worker waiting, and a later Close can join it. No unbounded
callback goroutines or retries are created. Business execution never waits on the
inspector's store or redactor. Overload can lose either start or terminal observations.

## Memory and SQL stores

| Budget | Memory | SQL |
| --- | --- | --- |
| Entries | 10,000 | 100,000 per application |
| Retained encoded payload | 32 MiB | 256 MiB per application |
| Retention | 1 hour | 24 hours |

The admission queue defaults to 1,024 observations / 16 MiB, each stored entry is
bounded to 64 KiB, and invocation history defaults to 32 stages (maximum 128).
Count and byte limits are enforced during writes; expired entries are excluded
from reads and `Prune(ctx)` explicitly removes them. Physical retention statistics
include expired records until pruning. Eviction counters survive SQL restarts.

`NewSQLStore(db, dialect, applicationName, StoreOptions{})` supports SQLite,
PostgreSQL and MySQL. The caller owns the connection. Constructors perform no I/O
and never migrate or reset data. Explicitly run `inspect.Migrate(ctx, db, dialect)`
or register `inspect.MigrationCommand(db, dialect)` as the `inspect:migrate` command.
Apply schema with administrative credentials outside request handling; MySQL DDL
is nontransactional. SQLite connections should enable foreign keys and a bounded
busy timeout; configure pool size and driver cancellation for your workload.
Application row locks serialize shared writers; failures are best effort and are
counted, never retried indefinitely. StoreOptions must agree across shared writers.

Listings use newest-first keyset pagination (creation time then public ID), default
50, maximum 200. Cursor positions remain stable as an invocation gains stages.
Filters include category, source, status, failures, text search, before time and
related identity. Numeric signed 64-bit SQL primary keys, unique public entry IDs,
and numeric local foreign keys follow framework conventions. Indexes cover
category, time, status/failure and activity/message relationships.

## Read-only endpoints

Under your mount prefix:

- `/api/entries`: `category`, `source`, `status`, `search`, `failures=true`,
  `related`, `cursor`, `limit`.
- `/api/entries/{id}`: merged detail and bounded stage history; missing/expired/pruned
  entries return 404, because history does not retain unbounded tombstones.
- `/api/entries/{id}/related`: root execution activity; add `by=message` for dispatch
  and job delivery navigation. Supports keyset pagination and filters.
- `/api/diagnostics`: application bus lifetime counters, current listeners, inspector
  queue drops, redaction/storage failures, truncation, retained bytes and evictions.

Browser details and filters are bookmarkable. The dashboard polls every two seconds
with visible connection errors and collection warnings. Pause only affects the
browser; collection continues. Lists and timelines paginate. Refresh resumes from
the newest page. The history may show running, failed, incomplete or truncated
entries; a missing bookmarked entry explicitly reports expiration or pruning.

## Verification

`make test`, `make lint`, and the race suite cover the collector, retention, body
ownership and safe routes. To exercise all SQL engines locally, set
`INSPECT_POSTGRES_DSN` and `INSPECT_MYSQL_DSN`, then run `go test ./inspect`.
SQLite always runs. Tests use channels for overload and cancellation synchronization.

Browser interaction tests own an ephemeral loopback fixture and require Playwright
only as a test dependency (install its Chromium browser separately). From the repo:

```sh
PLAYWRIGHT_MODULE=/path/to/node_modules/playwright node inspect/testdata/browser.cjs
```

Optionally set `PLAYWRIGHT_CHROMIUM_EXECUTABLE` to an installed Chromium executable.
The runner checks category/filter navigation, pagination, detail/related links,
pause/resume, diagnostics, connection failures, pruned entries, escaped hostile
content and sandboxed mail previews, and drains its fixture before exiting.
