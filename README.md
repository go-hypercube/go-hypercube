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

Set `WorkerOptions.OnJobEvent` to observe delivery and handler activity, confirmed
settlements, and settlement errors. Each `app.JobEvent` is a snapshot with the
message identity and attempt number. The callback runs serially on a separate
goroutine for each `Worker` call. When its buffer fills, the worker drops incoming
events and logs the drop count at shutdown. `Worker` drains buffered events
before returning, so callbacks should bound their own I/O. Use these events for
monitoring and the dead-letter queue for alerts that require durable delivery.

Migration SQL and its bookkeeping update share a transaction. Atomic schema
changes require a database with transactional DDL; MySQL DDL can implicitly commit.
Run one migration process at a time. Step rollback follows application time, with
migration name descending as the tie-breaker, and rejects missing migration
registrations before reverting any selected migration.

Configuration snapshots dotenv values with process environment variables taking
precedence, including explicitly empty variables. `config.NewEnvConfig("")` loads
only process environment variables. `Lookup` distinguishes missing and empty
values. `ReadInt` and `ReadFloat` now return `(value, error)` with
`config.ErrMissingKey` or `config.ErrInvalidValue`; they never silently accept an
invalid value as zero. `StringOr`, `IntOr`, and `FloatOr` apply defaults only to
missing keys. `config.Require` checks that required settings are present and
nonempty.

Database dialect selection is explicit and independent of environment key names.
Set `app.Options.DatabaseDialect` to `database.Postgres`, `database.MySQL`, or
`database.SQLite` from `github.com/go-hypercube/go-hypercube/database`. Missing and
unsupported dialects are rejected during construction. The database store exposes
separate apply/revert operations. Forced seeder completion records are replaced
inside a transaction, preserving the old record if replacement fails; arbitrary
external effects performed by seeders still need application-level idempotency.

The test suite includes scheduler event tests, real memory-queue worker tests,
and SQLite transaction tests. SQLite tests use `github.com/mattn/go-sqlite3` and
run when CGO is enabled. PostgreSQL and MySQL are covered by dialect/SQLMock tests;
those checks do not replace testing against their database engines.
