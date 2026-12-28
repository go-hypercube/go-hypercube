# Application Data Helpers Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Reduce application boilerplate with optional transaction scopes, deterministic forward cursor pagination, and explicitly projected API resources.

**Architecture:** Add transaction helpers to `database`, an independent `pagination` package, and a `resource` package whose output is ordinary JSON-encodable data. Transactions use `database/sql`; pagination takes typed application callbacks rather than generating SQL or requiring an ORM. Resource projection is explicit and works with the existing `web.Context.JSON` codec and error handling.

**Tech Stack:** Existing Go module/toolchain, `database/sql`, standard JSON/base64, existing sqlmock/testify and PostgreSQL/MySQL/SQLite test drivers. No new dependencies.

**Spec:** [Issue #52](https://github.com/go-hypercube/go-hypercube/issues/52), open with no comments when inspected on 2026-12-28. Its acceptance criteria are quoted below; API names and defaults in this plan are proposed implementation decisions.

## Global Constraints

- “Define transaction scope and connection ownership explicitly.”
- “Provide deterministic cursor pagination with stable ordering.”
- “Offer explicit API resource serialization that avoids accidental field exposure.”
- “Include standalone examples and supported SQL-dialect tests.”
- “without requiring a particular ORM.”
- Helpers require no `app.App`, plugin registration, implicit request transaction, or database configuration when unused.
- Follow repository documentation/error conventions, use `any`, and add no background goroutines. Callback work must honor its supplied context; examples use explicit deadlines.
- Use existing dialects: `database.Postgres`, `database.MySQL`, `database.SQLite`.
- Work on a feature/docs branch, preserve unrelated changes, and prepare the branch for a PR. Do not push or open a PR as part of this plan-only request.

## Existing Code and Boundaries

- `database/dialect.go`: supported dialects and placeholders; reuse these, without extending its private-template `Bind` helper into an arbitrary query parser.
- `internal/dbstore/sql.go`: existing caller-owned transaction pattern. Keep migration/seeder implementation outside this change; internal transaction ownership already has different requirements.
- `app/database.go`: SQL remains optional. No automatic transaction middleware or changes to app lifecycle/connection ownership.
- `web/response.go`: JSON renders through the selected server codec and encodes before writing. Resource helpers return DTOs for this path; they do not write HTTP responses.
- `web/router.go`: `APIResource` registers routes; it is unrelated to serialization. Explain this distinction in the resource docs.
- `app/sql_history_integration_test.go`, `internal/dbstore/integration_test.go`: existing live DSN and cgo SQLite testing patterns.
- `.github/workflows/go-test.yml`: already supplies PostgreSQL 18 and MySQL 8.4 plus DSNs to `go test -race ... ./...`; new live tests will run there automatically.

## File Structure

| Files | Responsibility |
| --- | --- |
| Create `database/transaction.go`, `database/transaction_test.go`, `database/README.md` | Explicit transaction ownership, failure cleanup, repository executor contract |
| Create `pagination/pagination.go`, `pagination/cursor.go`, `pagination/pagination_test.go`, `pagination/cursor_test.go`, `pagination/README.md` | Typed fetch/order contract, bounded cursor envelope, lookahead pagination |
| Create `resource/resource.go`, `resource/resource_test.go`, `resource/README.md`, `web/resource_test.go` | Explicit projection and envelopes, existing HTTP codec integration |
| Create `examples/data-helpers/main.go`, `examples/data-helpers/store.go`, `examples/data-helpers/store_test.go`, `examples/data-helpers/sqlite_test.go`, `examples/data-helpers/README.md`; modify `README.md`, `web/README.md` | Standalone composition, SQL adapters tested on each supported dialect, discoverability |

## Review Focus

1. Callback error/panic/cancellation must release the transaction without closing the caller's DB or connection; Task 1 tests cleanup, error identity, and reuse.
2. Repeated primary sort values need a unique immutable tie-breaker, and returned SQL ordering must agree with the comparator; Tasks 2 and 4 test ties and reject duplicate/reversed positions.
3. Client cursors can be malformed, huge, from another query, or contain integers beyond float64 precision; Task 2 bounds/validates decoding and retains typed values.
4. Projection failure on a later item must never return or write a partial response or fall back to serializing the source; Task 3 tests this with private-field markers.
5. Pagination must not promise a snapshot under inserts/deletes or sort-key mutation; Task 4 pins the documented insert/delete behavior and documents mutation limitations.

---

### Task 1: Explicit SQL transaction scopes

**Files:** Create `database/transaction.go`, `database/transaction_test.go`, `database/README.md`.

**Interfaces:**

```go
type DBTX interface {
    ExecContext(context.Context, string, ...any) (sql.Result, error)
    QueryContext(context.Context, string, ...any) (*sql.Rows, error)
    QueryRowContext(context.Context, string, ...any) *sql.Row
}
type Beginner interface {
    BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}
func WithTx(ctx context.Context, db Beginner, opts *sql.TxOptions,
    fn func(context.Context, DBTX) error) error
```

`*sql.DB` and `*sql.Conn` implement Beginner. DBTX is implemented by `*sql.DB`, `*sql.Conn`, and `*sql.Tx`; repositories accept it explicitly. Add sentinel `ErrInvalidTransaction` for nil/typed-nil beginners and nil callbacks. No hidden context lookup or nested/savepoint API.

- [x] **Step 1: Write failing ownership tests.** Using sqlmock, add `TestWithTxCommit`, `TestWithTxCallbackError`, `TestWithTxBeginError`, `TestWithTxCommitError`, `TestWithTxRollbackError`, `TestWithTxPanic`, `TestWithTxCancellation`, and `TestWithTxInvalidInput`. Assert one begin and one successful commit on success; rollback on callback failure; no callback when begin fails; TxOptions pass through unchanged. Inject sentinel callback/driver errors and assert `require.ErrorIs` after wrapping. When rollback also fails, assert both errors remain discoverable. Panic with a pointer marker, recover outside WithTx, and assert the identical marker after a rollback expectation.
- [x] **Step 2: Verify failure.** Run `go test ./database -run TestWithTx -count=1`; expect missing WithTx/types errors.
- [x] **Step 3: Implement the transaction contract.** WithTx owns only the transaction it starts: commit after successful callback and a final context check, otherwise roll back. Preserve begin/commit errors with context. Join callback/cancellation and rollback failures using `errors.Join`, ignoring `sql.ErrTxDone` during cleanup. Always arrange rollback cleanup, including panic and commit failure; a panic is rethrown unchanged. Use the existing typed-nil utility where appropriate. Do not retry callbacks or change pool settings, acquire a second connection, or close the supplied handle. Copy nonnil TxOptions before handing them to BeginTx.
- [x] **Step 4: Add scope tests and docs.** `TestWithTxCancellation` cancels inside the callback and returns nil: expect `errors.Is(err, context.Canceled)` and no commit. Add `TestWithTxConnectionOwnership` using sqlmock plus a caller-acquired `*sql.Conn`: later operations on the same Conn succeed, and only caller cleanup closes it. Assert operations on a captured executor after return fail with `sql.ErrTxDone`. Explain callbacks must close rows before returning, cannot retain the executor, and must use the passed executor for all transaction operations. Calling WithTx again on a pool creates an independent transaction; `*sql.Tx` does not implement Beginner. Document driver-specific isolation/read-only support, MySQL implicit DDL commits, commit failure uncertainty, and that external side effects are not rolled back.
- [x] **Step 5: Verify and commit.** Run `make fmt` and `go test ./database -count=1`; expect PASS. Commit these files as `feat(database): add explicit transaction scopes`.

### Task 2: Typed forward cursor pagination

**Files:** Create the six `pagination/` files listed above.

**Interfaces:** No dependency on SQL, web, resource, or app.

```go
type Request struct { After string; Limit int }
type Page[T any] struct { Items []T; NextCursor string; HasMore bool }
type Options[T, C any] struct {
    Scope string
    Fetch func(context.Context, *C, int) ([]T, error)
    Position func(T) C
    Compare func(C, C) int
    ValidatePosition func(C) error
}
func New[T, C any](opts Options[T, C]) (*Paginator[T, C], error)
func (p *Paginator[T, C]) Page(ctx context.Context, req Request) (Page[T], error)
```

All callbacks and a nonblank Scope are required. Add `ErrInvalidOptions`, `ErrInvalidLimit`, `ErrInvalidCursor`, and `ErrInvalidResult`. Limit zero means 20; accept 1–100; reject other values. Scope is an application-selected query identity incorporating ordering version and relevant filters/tenant. Paginator configuration is immutable; callbacks must be safe for concurrent invocation if the instance is shared.

- [x] **Step 1: Write failing page tests.** `TestPageLookahead` uses ordered positions `(rank,id)` with repeated rank: IDs `[1,2,3,4,5]`, limit 2 gives `[1,2]`, `[3,4]`, `[5]`, then no next cursor. Assert Fetch receives nil position initially, then the last *returned* row's position (not the lookahead row), with limit 3 on each call. Empty/nil fetch results produce nonnil empty Items and no cursor. Exact-limit and smaller final results have HasMore false; limit+1 has true. `TestPageLimits` checks 0, 1, 100, -1, 101 and ensures invalid requests never call Fetch.
- [x] **Step 2: Verify failure.** Run `go test ./pagination -count=1`; expect missing package/API failures.
- [x] **Step 3: Implement cursor encoding/decoding in `cursor.go`.** Keep functions private. Use raw URL base64 over a JSON envelope with `version:1`, `scope`, and typed `position`; decode directly into C, never through `map[string]any`/float64. Reject encoded tokens over 4096 bytes before decoding, invalid base64/JSON, trailing JSON, unknown envelope fields, unsupported versions, missing/null position, wrong scope, and positions rejected by ValidatePosition. Use a pointer for envelope position to distinguish missing/null from legitimate zero-valued C. Validate generated positions and bound outgoing cursor size too; generated invalid/unencodable/oversized positions are ErrInvalidResult. Do not include raw cursor values in errors.
- [x] **Step 4: Implement the paginator.** Validate options at New. Fetch `limit+1` synchronously with the same context; propagate/wrap callback errors and cancellation with identity intact, including a callback that returns success after cancellation. Validate every fetched position, including the lookahead, and require strict Compare ordering plus strict advancement beyond After. Reject excess rows, duplicates, and reversed results with ErrInvalidResult. Compare defines traversal order, so descending/mixed tuples work when the SQL matches. Return at most limit items, compute HasMore from lookahead, and encode the last returned position only when another page exists. Never query counts or offsets.
- [x] **Step 5: Add boundary tests.** `TestCursorValidation` covers each decode rejection and asserts no Fetch call; `TestCursorLargeInteger` round-trips `int64(9007199254740993)` exactly; `TestCursorScope` rejects a different filter/order/tenant scope. `TestPageInvalidResult` rejects duplicated IDs at tied rank, reversed rows, rows at/before After, too many rows, invalid positions and outgoing oversized/unsupported JSON values. `TestPageDescending` uses a descending tuple comparator. `TestPageErrors` asserts Fetch errors/cancellation survive errors.Is and failures return a zero page. Add a bounded decoder fuzz test: no panics and accepted cursors satisfy version/scope/position validation.
- [x] **Step 6: Document, verify, and commit.** Explain C includes every ORDER BY component plus a unique immutable tie-breaker; SQL collation/null handling and Compare must agree. Recommend non-null numeric/time keys; SQL NULL or locale-sensitive strings need an explicit application normalization contract. Tokens are unsigned and readable: never put secrets in them, always apply authorization and tenant filters server-side, and treat a cursor as a position rather than permission. No backward navigation, totals, or snapshot guarantee in this first version. Run `make fmt` and `go test ./pagination -count=1`; expect PASS. Commit as `feat(pagination): add typed stable cursor pagination`.

### Task 3: Explicit API resource projection

**Files:** Create `resource/resource.go`, `resource/resource_test.go`, `resource/README.md`, `web/resource_test.go`.

**Interfaces:** Consumes Task 2's Page. Resource imports pagination but no web/app/database package.

```go
type Mapper[T, R any] func(context.Context, T) (R, error)
type Document[R any] struct { Data R `json:"data"` }
type PageInfo struct {
    NextCursor string `json:"next_cursor,omitempty"`
    HasMore bool `json:"has_more"`
}
type PageDocument[R any] struct {
    Data []R `json:"data"`
    Page PageInfo `json:"page"`
}
func One[T, R any](ctx context.Context, source T, mapper Mapper[T, R]) (Document[R], error)
func Many[T, R any](ctx context.Context, source []T, mapper Mapper[T, R]) (Document[[]R], error)
func Paginated[T, R any](ctx context.Context, source pagination.Page[T], mapper Mapper[T, R]) (PageDocument[R], error)
```

Add `ErrInvalidMapper` for a nil mapper, even with an empty source. Mapper selects a dedicated response DTO; source values are never retained in an exported output field. No reflection-based model copying, tag-based denylist, model marshaling fallback, implicit relationship loading, or authorization policy inside these helpers.

- [x] **Step 1: Write failing projection tests.** Define a source with exported ID, Name, PasswordHash and Token fields, all populated with recognizable markers; map to a DTO with only ID and Name. `TestOneExplicitFields`, `TestManyExplicitFields`, `TestPaginatedExplicitFields` marshal results and assert exact selected JSON fields, no private field names/markers, collection order, and metadata copied unchanged. `TestManyEmpty` requires `{"data":[]}` for nil and empty sources.
- [x] **Step 2: Verify failure.** Run `go test ./resource -count=1`; expect missing package/API failures.
- [x] **Step 3: Implement the projection helpers.** Execute mappers synchronously in input order, passing the same context; validate nil callbacks and check cancellation before work, between items, and before successful return. On any error, return the zero output plus a wrapped error preserving identity; never return partial data. Do not recover application panics. Metadata is an explicitly constructed PageInfo, not a serialized pagination.Page containing original items.
- [x] **Step 4: Add failure and HTTP integration tests.** `TestProjectionFailure` fails on the second item and asserts zero output, no third call, and errors.Is. `TestProjectionCancellation` cancels during mapping and asserts no successful envelope. `TestInvalidMapper` checks all three functions. In `web/resource_test.go`, reuse `testSite`, `prepare`, `request`, and existing codec patterns to render envelopes through `c.JSON`; assert selected server codec is used and private markers stay absent. A handler must finish projection before c.JSON; projection failure returns an error, allowing the existing 500 handler without a partial 200/data prefix.
- [x] **Step 5: Document, verify, and commit.** Document dedicated output DTOs and explicit mapping of nested relationships: returning an entire source/nested model from a mapper can still expose its fields. Pass authorization/request context to the mapper, but load data in the application and avoid per-item database queries. Show both plain JSON encoding and `c.JSON`. Run `make fmt` and `go test ./resource ./web -count=1`; expect PASS. Commit as `feat(resource): add explicit API resource projection`.

### Task 4: Standalone composition and supported-dialect proof

**Files:** Create the six `examples/data-helpers/` files listed above; modify `README.md`, `web/README.md`.

**Interfaces:** Consume Tasks 1–3. Example package main owns:

```go
type position struct { Rank int64 `json:"rank"`; ID int64 `json:"id"` }
type user struct { ID int64; Rank int64; Name string; PasswordHash string }
type userResource struct { ID int64 `json:"id"`; Name string `json:"name"` }
func fetchUsers(ctx context.Context, db database.DBTX, dialect database.Dialect,
    after *position, limit int) ([]user, error)
func run(ctx context.Context, driver, dsn string, dialect database.Dialect) error
```

The table name `data_helper_users` and all columns are fixed application constants. SQL values use placeholders; no client-supplied identifiers. Match fixtures with an index on `(tenant_id, rank, id)` and a fixed server-side tenant constraint on every request. `run` is invoked by main with a 10s context, opens/closes its own DB, and only creates its schema in an explicitly selected disposable example database. Drivers: `pgx`, `mysql`, `sqlite3`; register the existing SQL drivers with blank imports in `main.go`. Default standalone run uses SQLite memory with one connection and requires cgo. Keep SQLite-only tests in `sqlite_test.go` under the existing cgo build-tag pattern; live PG/MySQL tests remain usable without cgo.

- [x] **Step 1: Write failing cross-dialect scenarios.** In `store_test.go`, use environment-gated `POSTGRES_DSN`/`MYSQL_DSN` following the existing patterns; an explicitly configured but unavailable database must fail rather than skip. In `sqlite_test.go` use `//go:build cgo` and `:memory:` with one connection. Each invokes the same scenario against the public helpers. Create the fixed example table without IF NOT EXISTS; fail on an existing table, and register DROP cleanup only after successful creation. Run scenarios sequentially in dedicated disposable databases, with bounded contexts and explicit rows.Close/rows.Err handling. Never drop an existing application table.
- [x] **Step 2: Verify failure.** Run `go test ./examples/data-helpers -count=1`; expect missing adapter/example failures.
- [x] **Step 3: Implement the SQL adapter and scenario.** First page uses `WHERE tenant_id = ? ORDER BY rank ASC, id ASC LIMIT ?`; subsequent pages add `AND (rank > ? OR (rank = ? AND id > ?))`. Use `Dialect.Placeholder` for positional arguments; group the seek predicate with parentheses so tenant filtering applies to every branch. Scan rank/ID into int64. Pass the exact matching lexicographic Compare/ValidatePosition callbacks and a tenant-specific Scope to pagination.New. Rows and schema setup remain application-owned, outside WithTx for MySQL DDL.
- [x] **Step 4: Prove transaction and pagination behavior on every dialect.** Shared tests use committed/rolled-back DML and confirm only committed rows persist and the borrowed DB is still usable. Walk tied ranks with page sizes 1, 2, and 100; concatenation equals the full ordered query once per ID, with no other tenant's rows. Include rank/ID above 2^53, empty/terminal pages, and descending traversal with matching comparator/predicates. Delete the row represented by a cursor and verify continuation still works from its stored tuple. Insert rows before/after a cursor between requests: earlier rows are not revisited and later rows can appear. Do not claim stable results if existing sort keys mutate; snapshot traversal requires an application-owned transaction/isolation policy and should not hold transactions across HTTP requests.
- [x] **Step 5: Finish the runnable example and usage docs.** `run` demonstrates WithTx for a multi-statement write, constructs a paginator using the caller-owned DB after the transaction completes, projects a page with resource.Paginated, and writes only the DTO envelope using standard JSON. README includes `go run ./examples/data-helpers`, PG/MySQL selection using documented driver/dialect/DSN environment settings, deadline/cleanup ownership, supported constraints, and a small HTTP composition snippet. Link all three helper READMEs from root README and resource usage from web README. Use only local disposable example data; no credentials in source beyond established local test settings.
- [x] **Step 6: Final verification.** Run `make fmt`, `make test`, `make lint`, and `go test -race ./...` with POSTGRES_DSN and MYSQL_DSN set to the existing disposable local services. Run `go test -v ./examples/data-helpers -count=1` and confirm PostgreSQL, MySQL, and cgo SQLite subtests actually execute, not merely skip. Smoke-run the default standalone example and inspect the projected JSON. No dependency changes are expected; run `go mod tidy` only if dependencies changed. If a required service/toolchain is unavailable, record the exact unverified check without claiming success.
- [x] **Step 7: Prepare the PR branch.** Inspect `git diff --check`, status, and the complete diff; confirm all public declarations/fields/methods and helper functions are documented. Commit as `test(data): demonstrate helpers across supported SQL dialects`. Prepare a PR description covering scope, API decisions, test results, and pagination consistency limits. Publish only when separately requested.

## Acceptance Coverage

| Issue requirement | Deliverable |
| --- | --- |
| Transaction scope and connection ownership | Task 1 API, docs, error/panic/cancellation/reuse tests; Task 4 real-database DML tests |
| Deterministic stable cursor pagination | Task 2 full-position/strict-order validation; Task 4 matching SQL ordering and tie/tenant tests |
| Explicit serialization without accidental field exposure | Task 3 mandatory DTO projection, no source fallback, HTTP/error-path tests |
| Standalone examples and supported SQL-dialect tests | Task 4 executable example and identical PG/MySQL/SQLite scenarios, using existing CI services |
| No particular ORM requirement | DBTX SQL interface, query-independent pagination callbacks, DTO-only resource output |

## Planning Validation

Plan-only change: implementation and tests have not been run. Self-review checked acceptance coverage, interface dependencies, and the five review risks against their owning tasks. Proposed first-release limits are forward pagination only, 20 default/100 maximum items, 4096-byte cursor tokens, unsigned scoped cursors, and explicit application-owned query/DTO adapters. The issue's three helpers can be reviewed independently as Tasks 1–3; Task 4 proves their composition. Defer generic SQL builders, ORM adapters, automatic transaction middleware/retries, savepoints, backward pagination, and automatic model serialization.

## Execution Record

Implemented on `feat/application-data-helpers`. Verified `make fmt`, `make test`, `make lint`, and the complete race suite with live PostgreSQL and MySQL DSNs. The shared example scenarios passed on PostgreSQL, MySQL, and SQLite; a standalone SQLite smoke run emitted only projected fields. Cursor fuzzing completed successfully. The physical SQL column uses `sort_rank` to avoid MySQL’s reserved `RANK` keyword; cursor DTOs retain `Rank`.
