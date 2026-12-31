# go-hypercube

This is an evolution & learned lessons from the legacy [go-light-framework](https://github.com/Nidal-Bakir/go-light-framework)

A batteries-included Go backend framework
---
The framework is in development. Execution APIs take `context.Context` as their
first argument, including `Setup`, `Boot`, commands, migrations, seeders, and job
handlers. Propagate that context to database, cache, HTTP, and queue calls.

Lifecycle and resource ownership:

- Host registration is frozen when setup begins. Registry getters return detached
  entries; migration definitions are copied on registration and retrieval. Plugin,
  job, command, and seeder implementations remain caller-owned and must keep their
  names stable. Call
  `Setup(ctx)` and then `Boot(ctx)` before starting the supplied scheduler or workers.
- Plugins may implement `plugin.Shutdowner` with
  `Shutdown(context.Context, *plugin.App) error`. Stop and join plugin-owned
  goroutines there. Cleanup runs once in reverse dependency order, including
  after a partially completed registration or boot.
- A setup or boot failure is terminal for that app instance. The original error
  is preserved; later startup/execution attempts return `app.ErrStartupFailed`.
  Create a new instance to retry startup.
- On normal shutdown, cancel and wait for workers, stop the scheduler, then call
  `Shutdown(ctx)` with a fresh cleanup context. Plugin cleanup has a maximum
  context budget of 30 seconds. Close injected database, cache, queue, and
  scheduler resources in their owning code.
- Lifecycle transitions (`Setup`, `Boot`, `Shutdown`) are serialized without
  holding a mutex during plugin callbacks. Waiting callers observe their own
  context cancellation, including time spent waiting for startup to finish.

`job.Job.Handle` now has this signature:

```go
Handle(ctx context.Context, app *job.App, payload []byte) error
```

Commands and seeders implement `Run(context.Context, *App)` in their respective
packages. Plugin `Register` and `Boot` also receive context first.
`WorkerOptions.JobTimeout` defaults to one minute and `SettlementTimeout` defaults
to five seconds. Handlers must observe cancellation; Go cannot forcibly terminate
code that ignores its context. Queue acknowledgement, retry, and dead-letter calls
receive a separate bounded context so worker cancellation still allows settlement.
Dispatch stamps `app.DefaultVisibilityTimeout` (two minutes) when no explicit or
per-job visibility is supplied. Workers require positive message visibility and
reserve settlement time plus an overhead margin inside that window. They do not
renew visibility at startup. The initial cutoff is estimated after `Pop` returns;
the margin is a cushion for delivery latency, not an exact backend deadline.

A handler may explicitly call `app.ExtendVisibility(ctx)` at progress checkpoints.
This resets the current delivery's visibility using its original dispatched
duration and moves the worker's lease-based execution cutoff. It does not change
future attempts or extend the overall `WorkerOptions.JobTimeout` deadline. Set a
suitable `JobTimeout` on workers running longer jobs. For example, inside a
chunked handler:

```go
for _, chunk := range chunks {
    if err := app.ExtendVisibility(ctx); err != nil {
        return err
    }
    if err := processChunk(ctx, chunk); err != nil {
        return err
    }
}
```

Renew before the cutoff and keep each chunk comfortably within the visibility
window, including settlement and overhead. Renewal is bounded by both the supplied
context and handler cancellation. Backend errors grant no extra execution time;
handlers can return the error or retry while time remains. A confirmed lost
delivery cancels execution immediately. Unsupported drivers (including RabbitMQ)
return `job.ErrVisibilityExtensionUnavailable`; they do not silently renew.

The handler context's `Deadline()` reflects the fixed overall deadline (or an
earlier parent deadline). Lease expiry cancels it earlier, with
`ctx.Err() == context.Canceled` and
`context.Cause(ctx) == context.DeadlineExceeded`. Handlers must respect cancellation
and remain idempotent; visibility renewal cannot guarantee exclusive execution.
Handler panics become `app.JobPanicError` with a captured stack and follow normal
retry/dead-letter handling. Scheduled callback errors reach scheduler error listeners.

Framework notifications use the application-owned [event bus](event/README.md).
Subscribe with `event.Subscribe[T](application.Events(), options, handler)` or use
`Observe` to watch every event type. Each listener has an independent bounded
buffer and worker; slow listeners drop incoming notifications rather than block
application work. `Subscription.Stats()` reports losses and listener failures.

Host listeners registered before `Setup` can observe startup. Plugin, job,
command, and seeder scopes expose `Events` with their namespace attached.
Subscriptions receive only future events and never replay history. Plugin listeners
must initialize callback dependencies before subscribing during `Register`.

The framework publishes lifecycle, plugin, migration, command, seeder,
worker, job dispatch/delivery, and scheduled execution notifications. Starts and
outcomes share an operation ID; migration batches report confirmed partial progress.
`app.JobEvent` retains message/attempt identity and confirmed settlement outcomes.
`Worker` returns independently of observer delivery; use `Events().Flush(ctx)`
for host listeners or `Subscription.Flush(ctx)` before inspecting observations.

Stop workers and the scheduler before application shutdown. Plugin-owned listeners
are stopped before plugin resource cleanup; host listeners remain active through
shutdown notifications, then drain. Host callbacks must not depend on plugin
resources during teardown or call application lifecycle methods. Callbacks must
honor cancellation. If a plugin listener cannot stop within the shutdown deadline,
cleanup is skipped to avoid releasing resources still in use, and shutdown reports
the error. This bus is for best-effort notifications; use the job queue for durable work.

Migration SQL and its bookkeeping update share a transaction. Atomic schema
changes require a database with transactional DDL; MySQL DDL can implicitly commit.
Run one migration process at a time. Step rollback follows application time, with
migration name descending as the tie-breaker, and rejects missing migration
registrations before reverting any selected migration. A full teardown checks
the entire applied history first, including namespaces from removed plugins.
A named rollback target must already be applied. Listing history on a fresh
database returns an empty list.
`MigrationState` is read-only and reports registered migrations as pending when
the history table does not exist.

MySQL compares migration namespaces and names byte for byte and accepts up to
764 bytes for each. PostgreSQL uses `TEXT` for both keys. Migration parsing
requires an explicit database dialect through `migration.ParseRawMigration`
or `migration.ExtractFromEmbedFs`.

Configuration snapshots dotenv values with process environment variables taking
precedence, including explicitly empty variables. `config.NewEnvConfig("")` loads
only process environment variables. `Lookup` distinguishes missing and empty
values. `ReadInt` and `ReadFloat` now return `(value, error)` with
`config.ErrMissingKey` or `config.ErrInvalidValue`; they never silently accept an
invalid value as zero. `StringOr`, `IntOr`, and `FloatOr` apply defaults only to
missing keys. `config.Require` checks that required settings are present and
nonempty.
Dotenv supports `export`, `=` or `:` assignments, comments, and quoted multiline
values. Single quotes preserve literals; unquoted and double-quoted values expand
`$NAME` and `${NAME}` against process variables and earlier assignments.
Expanded values are copied literally, and syntax errors omit configuration values.

Database dialect selection is explicit and independent of environment key names.
Set `app.Options.DatabaseDialect` to `database.Postgres`, `database.MySQL`, or
`database.SQLite` from `github.com/go-hypercube/go-hypercube/database`. Missing and
unsupported dialects are rejected during construction. The database store exposes
separate apply/revert operations.

Seeder runs take a database claim on the exact namespace and name. Overlapping
calls for the same key return `app.ErrSeederRunning`, including forced calls.
A failed forced run preserves the previous success. Use `force=true` to retry it.
Make callbacks idempotent because their effects and the completion record commit
separately. If a runner crashes or a successful callback’s history write fails,
its claim stays in `hypercube_seeder_claims`.
Before clearing it, confirm the runner has stopped and reconcile its effects and
history. Delete only the row matching the observed namespace, name, and token.

`SeederState` works on read-only connections and reports every registered seeder
as pending before the first run. The first writer creates the history and claim
tables. MySQL accepts up to 764 bytes per key component. PostgreSQL stores
completion times as `TIMESTAMPTZ`.

The test suite includes scheduler event tests, real memory-queue worker tests,
and SQLite transaction tests. SQLite tests use `github.com/mattn/go-sqlite3` and
run when CGO is enabled. PostgreSQL and MySQL are covered by dialect/SQLMock tests;
those checks do not replace testing against their database engines.

## HTTP and browser applications

The first-party [`web` package](web/README.md) provides fluent routing, named URLs,
resource controllers, middleware, request validation, sessions, CSRF protection,
Go templates, and coordinated startup/shutdown. The core remains independent of
HTTP. Run `go run ./examples/web` for a local form and JSON API example, or use the
package's bootstrap contract in generated projects.

## Authentication and shared sessions

The [`i18n` package](i18n/README.md) provides shared English/Arabic message catalogs,
named placeholders, plurals, request language selection, and application overrides
for every built-in user-facing translation. Inject a translator through
`app.Options.Translator` to add languages or customize framework wording.

The optional first-party [`hypercube-auth` plugin](https://github.com/go-hypercube/hypercube-auth/blob/main/README.md) provides password,
OAuth/OIDC and MFA flows, browser authentication, and API access/refresh tokens.
Import `github.com/go-hypercube/hypercube-auth` and register it explicitly with
`application.UsePlugin`. Its repository owns the auth example, migrations,
translations, and authentication event types. English/Arabic catalogs load
automatically during application setup; application overrides still take precedence.

The [`session` package](session/README.md) provides string session data with
cache-only, SQL-only, or SQL-plus-cache storage and replaceable random/JWT token
strategies. Configure the application provider through `app.Options.Sessions`;
web and auth consume it without adding authentication dependencies to `app`.

## File storage

The optional [`storage` package](storage/README.md) provides a shared manager with
application-defined typed disk keys, streaming object operations, paginated
listing, same-store copy, signed uploads/downloads, and resumable multipart
uploads. Inject it through `app.Options.Storage`; access the same manager from
HTTP handlers, plugins, jobs, commands, and seeders. Every lookup names a typed
disk key; there is no default disk or fallback. Independent local and
S3-compatible driver modules implement the contract without adding provider SDKs
to the framework. The host owns driver shutdown and application authorization.

## Testing with CI services

Run ordinary tests without service variables:

```sh
go test -race -count=1 -timeout=5m -v ./...
make lint
```

The following variables configure tests only. An unset variable skips its live suite; a configured but unreachable service fails readiness. CI runs the live suites alongside the existing unit tests.

```sh
docker run --rm -d --name hc-test-postgres -p 15432:5432 -e POSTGRES_DB=hypercube_test -e POSTGRES_USER=hypercube -e POSTGRES_PASSWORD=localtest postgres:18
docker run --rm -d --name hc-test-mysql -p 13306:3306 -e MYSQL_DATABASE=hypercube_test -e MYSQL_USER=hypercube -e MYSQL_PASSWORD=localtest -e MYSQL_RANDOM_ROOT_PASSWORD=yes mysql:8.4

# Wait until pg_isready and mysqladmin ping succeed, then:
export POSTGRES_DSN='postgres://hypercube:localtest@127.0.0.1:15432/hypercube_test?sslmode=disable'
export MYSQL_DSN='hypercube:localtest@tcp(127.0.0.1:13306)/hypercube_test?parseTime=true&loc=UTC'
go test -race -count=1 -timeout=5m -v ./...
```

Live suites use unique namespaces or resource names and bounded contexts. Cleanup removes only test-owned resources; shared adapter schema tables remain. To check repeatability, run the same command with `-count=2`. Container checks require Docker-capable execution or GitHub Actions.

Use dedicated test databases without auth/session tables or framework history tables (`hypercube_migrations`, `hypercube_seeders`, `hypercube_seeder_claims`). The history suite refuses pre-existing framework history before registering cleanup. PostgreSQL/MySQL reuse migration-history and seeder-claim scenarios; transactional DDL assertions remain SQLite-specific because MySQL implicitly commits DDL. Also run `make test`.

Job payload encryption, persistent key configuration, policy, protocol, and rotation
are documented in [job/payload](job/payload/README.md).

## Applications without SQL

Omit both `Database` and `DatabaseDialect` to run an application without a shared
SQL connection. Only a logger is required. For example:

```go
application, err := app.New(&app.Options{
    Logger: slog.Default(),
})
```

See `go run ./examples/web` for a complete SQL-free HTTP application, including
browser sessions and stateless API routes. No NoSQL adapter is needed for stateless
handlers; applications can inject their external-service clients as usual.

| Shared database | Dialect | Construction |
|---|---|---|
| nil | empty | SQL-free application |
| nil | nonempty | `database.ErrDatabaseRequired` |
| supplied | postgres, mysql, sqlite | SQL-enabled application |
| supplied | empty or unsupported | `database.ErrUnsupportedDialect` |

`application.DB()` and scoped plugin/command/job `DB` fields are nil in SQL-free
applications; their dialect is empty. Supplied connections remain caller-owned.
The framework does not open, ping, migrate, or close them during setup/shutdown.

SQL-dependent plugins implement the optional `plugin.DatabaseRequirer` contract:

```go
// RequiresDatabase declares this plugin's use of shared SQL before registration.
func (p *Plugin) RequiresDatabase() bool { return true }
```

Setup validates all declared requirements before entering plugin registration.
Custom commands/jobs needing SQL should belong to a declaring plugin or have
that dependency validated by their owner's setup code. The framework cannot
infer database use inside arbitrary callbacks.

Nonempty migration/seeder registration requires SQL. Host registration fails
immediately; plugin-returned registrations fail setup and trigger normal cleanup,
including the plugin whose registration was entered. Even a seeder that calls an
external service needs SQL for framework run history and coordination. Empty
registration batches and registry listings remain valid without SQL.

Migration/seeder execution and SQL status APIs return an error matching
`database.ErrDatabaseRequired` without a shared database, including empty registries.
The documented nonpositive `RollbackSteps` no-op remains available. Existing
lifecycle/setup errors take precedence. Inspect wrapped errors with
`errors.Is(err, database.ErrDatabaseRequired)`; diagnostics identify the feature or
plugin. Setup failure remains terminal for that application instance.

Cache, queue, and session providers validate their own explicitly supplied
connections. A SQL-backed provider with its own valid connection can be injected
without a shared application database; it retains its own SQL requirement and
resource ownership. The default session provider uses the supplied cache.

`database.ErrDatabaseRequired` is shared by the application, SQL sessions, and
SQL auth/cache/queue/rate-limiter constructors. Session option validation errors also
match `session.ErrInvalidOptions`.

Plugins can also check their scoped `DB` inside `Register` (during setup) or
`Boot` and return `database.ErrDatabaseRequired` themselves. The application
wraps the error with the plugin name, performs normal startup-failure cleanup,
and preserves `errors.Is(err, database.ErrDatabaseRequired)` through subsequent
terminal startup/execution errors. This supports dependencies selected dynamically
by the plugin; the optional preflight declaration remains useful for known needs.

## Optional cache and queue

Cache and queue can each be omitted independently, with or without shared SQL.
No fallback providers are created. `Cache()` and scoped `Cache` fields are nil
when omitted. `Sessions()` is nil unless a cache or explicit session provider is
supplied. Scoped constructors copy these values without allocating replacements.
Injected cache, queue, session storage, SQL pools and schedulers remain caller-owned.

| Cache | Queue | Default sessions | Available operations |
|---|---|---|---|
| absent | absent | nil | stateless HTTP, synchronous services, direct schedules |
| supplied | absent | cache-backed | browser sessions, synchronous services, direct schedules |
| absent | supplied | nil | stateless HTTP, queued jobs, workers, scheduled dispatch |
| supplied | supplied | cache-backed | all of the above |

`Options.Sessions` overrides the default cache-backed provider. Default sessions use a 2h lifetime, a 5s store timeout, and the `hypercube:session:` namespace. Named environment settings never affect construction.
A SQL session provider may use its own pool with no shared SQL or cache. Typed-nil
cache/queue implementations are rejected with `cache.ErrCacheRequired` or
`queue.ErrQueueRequired`. Invalid injected session providers fail construction.

Plugins may implement `plugin.CacheRequirer` and `plugin.QueueRequirer`, with pure
`RequiresCache() bool` and `RequiresQueue() bool` methods. Setup checks these and
SQL declarations before any Register callback. Nonempty job registration requires
a queue and validates before changing the job registry; empty batches succeed.
Workers require a queue before starting goroutines. Scheduled dispatch requires a
queue before installing a schedule; direct callbacks require only a scheduler.
Absent-queue dispatch and validation match both `queue.ErrQueueRequired` and
`job.ErrDispatchUnavailable`. Existing lifecycle errors take precedence.

Browser routes validate `web.WithSessionProvider` first, then the application
provider. Missing providers fail handler preparation with `session.ErrProviderRequired`
and trigger application cleanup. `web.BearerSessions(provider)` now returns
`(web.Middleware, error)` and validates at setup. Requests without an attached
session still receive `web.ErrSessionUnavailable` from `Context.Session()`.

Run `go run ./examples/stateless` for HTTP without database, cache or queue.
The browser example `go run ./examples/web` supplies only its session cache.

## Testing applications

Use [`apptest`](apptest/README.md) for an unstarted application with isolated
memory cache/session storage, a recording queue, and automatic cleanup. Explicit
application dependencies take precedence; injected resources remain caller-owned.
[`job/jobtest`](job/jobtest/README.md) records real dispatch submissions without
starting workers. [`web/webtest`](web/webtest/README.md) prepares the existing
HTTP handler, sends JSON and credentials through normal middleware, and checks
responses. See [runnable examples](examples/testing/testing_test.go) for lifecycle,
HTTP, dispatch recording, and parallel isolation.

## Application health

Opt-in liveness, readiness, and authorized diagnostic routes are available through
`site.Health("/health", authorize)`. Checks use explicit dependency selection and
bounded contexts. See [the health guide](health/README.md) for configuration and
shutdown integration.

The standalone `config` loader supplies values only when application code calls it.
Applications map values into typed service options; app.New requires no configuration store.
Payload encryption is disabled unless JobPayloadEncryption is explicitly supplied.

## Application data helpers

Optional [SQL transaction scopes](database/README.md) make connection ownership
explicit. [Typed cursor pagination](pagination/README.md) accepts application
queries with a stable full ordering tuple. [API resources](resource/README.md)
map models to explicitly selected response fields before serialization.
None requires an ORM or an application instance. See the
[standalone example and SQL-dialect tests](examples/data-helpers/README.md).


## SQL row identities during development

Framework and bundled example tables use a database-generated signed 64-bit `id`
primary key. PostgreSQL uses `BIGINT GENERATED ALWAYS AS IDENTITY`, MySQL uses
`BIGINT AUTO_INCREMENT`, and SQLite uses `INTEGER PRIMARY KEY AUTOINCREMENT`.
Public UUIDs and opaque record identifiers remain unique secondary identifiers
(`public_id`); derived hashes use named lookup columns. Internal relationships
use numeric foreign keys. Standalone authorization subjects and notification
recipients remain external strings. Public Go fields, routes, and JSON IDs keep
their existing meaning. Notification pagination still orders by public delivery ID.

These initial schemas replace the development schemas; no backfill is provided.
Before using them with an existing development database, deliberately reset or
recreate that disposable database and reapply migrations and seeders. Back up any
needed data first. Startup does not automatically erase or convert existing data.
Generated IDs increase for successful sequential inserts, but need not be gapless
or reflect transaction commit order. Upserts retain the existing numeric identity.

### Developer workbench

The opt-in [`inspect`](inspect) package provides an embedded, authorized dashboard,
read-only JSON API, correlated request/job timelines, dependency watchers, redaction,
and bounded memory or SQL history. See its [setup guide](inspect/README.md) and
[runnable example](examples/inspect). Collection and previews require explicit setup.

### Coordinating cache locks

All cache drivers support immediate, expiring `Cache.Lock` ownership with explicit
`Renew` and owner-safe `Release`. Memory coordinates one instance; Redis, Valkey,
and SQL coordinate shared clients and processes. Optional `scheduler.JobConfig.Lock`
coordinates direct callbacks or enqueueing with cooperative TTL cancellation.
Jobs can acquire resource locks through their existing `job.App.Cache`, while
queue delivery leases retain their existing visibility and settlement behavior.
See [cache lock semantics and examples](cache/README.md) for scoping, retry, cleanup,
and native gocron adapter guarantees.

## Transactional job dispatch

The optional [SQL outbox](outbox/README.md) records encrypted job delivery intent
in the same transaction as business writes. Use `DispatchTx` inside
`database.WithTx`, then run a caller-owned `RelayOutbox` worker. Recoverable
handoff works with every queue backend; handlers must tolerate duplicates.
See [the compiling example](examples/transactional-outbox/main.go).

Application encryption and signing can share one persistent `APP_KEY` master
through purpose-separated derived keys. See [master keys and rotation](appkey/README.md)
for current/previous configuration, rolling deployment and retirement procedures.
