# Database helpers

`database` defines PostgreSQL, MySQL, and SQLite dialects and optional SQL
transaction helpers. No application or ORM is required.

```go
ctx, cancel := context.WithTimeout(parent, 5*time.Second)
defer cancel()
err := database.WithTx(ctx, db, nil, func(ctx context.Context, tx database.DBTX) error {
    if err := debit(ctx, tx, account, amount); err != nil {
        return err
    }
    return credit(ctx, tx, recipient, amount)
})
```

Repositories accept `database.DBTX`, implemented by `*sql.DB`, `*sql.Conn`, and
`*sql.Tx`. The caller owns the pool/connection and closes it; WithTx owns only
its new transaction. It commits after success, rolls back on error,
cancellation, or panic, and preserves underlying errors for `errors.Is`.
Observed rollback failures are joined to returned errors; on panic the original value
propagates and cleanup errors are discarded. A failed commit may have an unknown
outcome: do not retry external side effects automatically.

Use only the passed executor inside the callback, close rows before returning,
and do not retain the executor afterward. No implicit transaction is stored in
context. A second WithTx on a pool creates an independent transaction, not a
nested scope; `*sql.Tx` does not implement `Beginner`. A caller-acquired
`*sql.Conn` normally remains usable after a successful scope. The helper never
explicitly closes it, but after cancellation `database/sql` may roll back
asynchronously and discard the connection depending on driver support. Reuse
after cancellation is not guaranteed. Errors from automatic rollback are not
observable by the helper; only errors observed by its own rollback are joined.

Pass `*sql.TxOptions` explicitly when needed. Isolation and read-only support
are driver-specific; MySQL DDL can commit implicitly. External side effects
such as mail or HTTP calls are not rolled back. All callback work must honor
its context; the helper starts no goroutines and cannot interrupt arbitrary Go
code.

See [the standalone example](../examples/data-helpers/README.md) for composition
with pagination and API resources.
