# Standalone application data helpers

Run from the repository root (SQLite requires cgo):

```sh
go run ./examples/data-helpers
```

No Hypercube app, web server, or ORM is created. The program opens an in-memory
SQLite database, creates a disposable table and ordering index, inserts three
users in one explicit transaction, walks two forward pages, and prints projected
JSON. Only `id` and `name` appear in `data`; stored password hashes never do.

For PostgreSQL or MySQL, explicitly select a **disposable** database:

```sh
DATA_HELPERS_DRIVER=pgx DATA_HELPERS_DIALECT=postgres \
  DATA_HELPERS_DSN="$POSTGRES_DSN" go run ./examples/data-helpers

DATA_HELPERS_DRIVER=mysql DATA_HELPERS_DIALECT=mysql \
  DATA_HELPERS_DSN="$MYSQL_DSN" go run ./examples/data-helpers
```

A blank DSN is rejected before opening the database, so unset variables cannot
silently select ambient driver defaults.

The executable owns its pool, creates `data_helper_users`, and drops only the
table it successfully created. It refuses an existing table. Schema operations
are outside transactions because MySQL DDL commits implicitly. The complete run
has a 10-second context; cleanup gets a separate 5-second budget. Never point the
example at production. Driver names are `pgx`, `mysql`, and `sqlite3`; dialects
are `postgres`, `mysql`, and `sqlite` respectively.

Repositories accept `database.DBTX`, so the same functions use a caller-owned
pool or the executor passed to `database.WithTx`. Close query rows before a
transaction callback returns. The helper never explicitly closes your pool or borrowed connection. After
cancellation, database/sql may discard a borrowed connection depending on the
driver; reuse is not guaranteed, and automatic rollback errors are not observable
by the helper. There is no implicit context-based transaction lookup.

The SQL adapter is intentionally application code. It orders by
`sort_rank ASC, id ASC`, always applies a server-selected tenant ID, and uses:

```sql
WHERE tenant_id = ?
  AND (sort_rank > ? OR (sort_rank = ? AND id > ?))
ORDER BY sort_rank ASC, id ASC
LIMIT ?
```

PostgreSQL uses numbered placeholders. The `(tenant_id, sort_rank, id)` index
supports this traversal. `position` includes both keys as int64, with a unique,
immutable ID breaking tied ranks; Compare follows exactly the same tuple order.
The descending adapter reverses both operators and ordering. `sort_rank` avoids
the reserved MySQL `RANK` identifier. There are no dynamic client identifiers.

Cursors are readable and unsigned. Server-side tenant/authorization constraints
must apply even when a cursor is supplied. The scope includes tenant, direction,
and ordering version; applications should also include their effective filters.
Rows inserted before a boundary are not revisited, later rows may appear, and a
deleted boundary row does not prevent continuation. Mutating existing sort keys
can skip or repeat rows. There is no snapshot guarantee across requests; avoid
holding a transaction open across HTTP requests.

In an HTTP handler, load data and complete projection before writing:

```go
page, err := paginator.Page(c.Request.Context(), pagination.Request{
    After: c.Query("after"), Limit: 20,
})
if err != nil {
    if errors.Is(err, pagination.ErrInvalidCursor) || errors.Is(err, pagination.ErrInvalidLimit) {
        return web.Abort(http.StatusBadRequest, "Invalid pagination request")
    }
    return err
}
doc, err := resource.Paginated(c.Request.Context(), page, projectUser)
if err != nil { return err }
return c.JSON(http.StatusOK, doc)
```

Explicit resource DTOs also need explicit mapping of nested models. Returning a
model from the mapper can still expose its fields. Load relationships in batches
before mapping instead of querying once per row.

Tests use the existing drivers and service settings:

```sh
# SQLite always runs when cgo is enabled; live tests skip only when DSNs are absent.
POSTGRES_DSN="$POSTGRES_DSN" MYSQL_DSN="$MYSQL_DSN" \
  go test -v ./examples/data-helpers -count=1
```

All three backends run the same scenario: committed/rolled-back DML, pool reuse,
tied ranks at several page sizes, large int64 keys, tenant isolation, descending
traversal, terminal results, deleted boundaries, and between-page inserts. Tests
use bounded contexts, sequential scenarios, and cleanup only for their new table.
Configured unreachable databases fail. Existing CI already supplies PG/MySQL DSNs.

Helper contracts: [transactions](../../database/README.md),
[pagination](../../pagination/README.md), [resources](../../resource/README.md).
