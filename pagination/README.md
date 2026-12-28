# Cursor pagination

`pagination.New[T, C]` accepts a query scope and four callbacks: `Fetch`,
`Position`, `Compare`, and `ValidatePosition`. It needs no ORM, SQL connection,
HTTP server, or application. See the [runnable SQL example](../examples/data-helpers/README.md)
for a complete adapter.

```go
p, err := pagination.New(pagination.Options[User, Position]{
    Scope: "users:tenant-7:rank-id:v1",
    Fetch: fetchUsers, // func(context.Context, *Position, int) ([]User, error)
    Position: userPosition,
    Compare: comparePosition,
    ValidatePosition: validatePosition,
})
if err != nil { return err }
page, err := p.Page(ctx, pagination.Request{After: cursor, Limit: 20})
```

Fetch receives nil for the first boundary, otherwise a typed position, and a
limit including one lookahead row. It must not mutate the boundary. Return rows
strictly after that tuple in exactly Compare order, at most the supplied limit.
The helper checks every position, including lookahead, for validity and strict
advancement; duplicates or reversed results fail with `ErrInvalidResult`. It
cannot prove the adapter did not omit rows. NextCursor uses the last returned
row, never the lookahead row. Empty successful pages have nonnil empty Items.

C should be a concrete JSON value type containing **every ORDER BY component**
and a unique immutable tie-breaker, such as `(rank, id)`. Prefer non-null numeric
or normalized time keys. Collation-sensitive strings and SQL NULL need explicit
normalization matching both SQL and Compare. Descending or mixed orders work
when the comparator and seek predicates agree. ValidatePosition must reject
missing required fields after decoding; zero values are valid only if the
application allows them. All callbacks are required; callers own their work,
resource cleanup, deadlines, and concurrency safety.

Limit zero selects 20. Explicit limits must be 1–100. There are no totals,
OFFSET queries, or backward navigation. Fetch errors retain `errors.Is` identity.
Cursors are raw URL base64 JSON with version 1, scope, and a typed position;
encoded input and output are capped at 4096 bytes. Invalid cursors fail before
Fetch. Integer keys are decoded directly into their concrete type, preserving
int64 precision.

Tokens are **readable and unsigned**. Never put secrets in them. A scope should
include the server-selected tenant, filters, and ordering version; it detects
accidental cross-query reuse but is not proof of authorization. Always apply
server-side authorization and tenant filters in Fetch regardless of cursor data.
Clients can choose their own positions.

Keyset traversal is deterministic for unchanged rows, not a cross-request
snapshot. Inserts after a boundary may appear; inserts before it are not
revisited. A deleted boundary row still works because its tuple is in the
cursor. Mutating sort keys may skip or repeat rows. Snapshot traversal needs an
application-owned transaction/isolation strategy; avoid holding SQL transactions
across HTTP requests.
