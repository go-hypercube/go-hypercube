# Rate limiting

`Limiter.Allow(ctx, key, cost)` atomically consumes the entire positive cost or
rejects it without consuming quota. Admission does not wait for capacity. The
interface has no HTTP or storage dependencies. `Func` adapts a user callback.

```go
policy := ratelimiter.Policy{
    Algorithm: ratelimiter.TokenBucket,
    Limit: 100,
    Period: time.Minute,
    Burst: 20,
}
limiter, err := memory.New(policy) // hypercube-ratelimiter-memory
if err != nil { return err }
result, err := limiter.Allow(ctx, "user:42", 2)
```

An error invalidates the result. Storage failures may have an unknown write
outcome: do not automatically retry an admission. A normal rejection has no
error. `Remaining` is whole available cost units after the decision; `Limit` is
the window allowance or burst capacity. Custom callbacks may report `-1` for
unknown quota metadata. `RetryAfter` is zero on admission, positive for an
estimated delay until the same cost fits without competing traffic, and `-1`
for unknown or impossible retry (including cost above capacity).

## Policies

| Algorithm | Behavior |
| --- | --- |
| `FixedWindow` | Epoch-aligned windows; allows boundary bursts. |
| `SlidingWindow` | Exact weighted event log for `(now-period, now]`. |
| `SlidingWindowCounter` | Current counter plus previous counter weighted by overlap; approximate. |
| `TokenBucket` | Initially full burst, continuous fractional refill. |
| `GCRA` | Virtual scheduling with burst tolerance; admission only, no queue. |

Windows require `Burst: 0`. Buckets default zero burst to `Limit`. Limits and
bursts must be in `[1, 1e9]`. Periods must be whole microseconds in `[1us, 24h]`;
bucket full-refill time cannot exceed 24 hours. Retry estimates round upward to
a microsecond. SQLite's effective clock resolution is generally milliseconds.
Policies are immutable. Shared drivers fingerprint namespace and normalized
policy; changing policy starts a fresh budget. Choose separate namespaces for
independent rules even when their policies match. Exact logs cost memory and
storage proportional to accepted events in the period. Counter windows trade
accuracy for constant state size. Rate limiting is separate from concurrency
limiting (`middleware.Throttle`).

## Drivers

- `hypercube-ratelimiter-memory`: each instance owns its own budget; reuse the
  instance across consumers. Call `DeleteExpired(ctx)` from your scheduler.
- `hypercube-ratelimiter-redis` and `hypercube-ratelimiter-valkey`: pass a borrowed
  client, policy, and namespace to `New`. Fixed windows require Redis 8.8+ or Valkey 9.2+ and a whole-millisecond period. They use one bounded INCREX with absolute expiry. For the remaining algorithms, server-time reads and atomic conditional
  commit scripts serialize updates across clients. Proven conflicts retry until
  the context expires; use request deadlines. Unique transition IDs make replay
  of a commit idempotent while its state remains current. Redis commit commands explicitly disable client transport retries. Valkey
  EVAL commands are writes and are not automatically retried on transport errors.
  Application-level transport errors are never retried.
  State lives in one key per identity, so all scripts work within a cluster slot.
  Exact logs are JSON state and require O(events) transfer and processing per
  admission; this implementation prioritizes shared semantics over high throughput.
- `hypercube-ratelimiter-sql`: pass `*sql.DB`, dialect, policy, namespace to `New`;
  call `Migrate(ctx)` before traffic. Supports PostgreSQL, MySQL 8/InnoDB and
  SQLite. SQL transactions lock parent rows; exact logs use an indexed event
  table. Configure a finite SQLite busy timeout, usually WAL mode, and a finite
  context deadline. Database errors are propagated, not automatically retried.
  Call `DeleteExpired(ctx)` periodically. Exact event sets are rewritten within
  each admission transaction, so SQL is intended for modest limiter workloads.

Clients, database pools, scheduling, and shutdown belong to the caller. No driver
starts background goroutines. Memory uses an injectable clock; shared drivers
use server time. Backward clock movement is clamped within each live state.
Cleanup and TTLs discard state only once forgetting it cannot restore capacity
prematurely. Distributed guarantees assume the backing service retains committed
state; eviction, failover data loss, and manual deletion can reset budgets.

## HTTP middleware

```go
m, err := middleware.RateLimit(middleware.RateLimitOptions{
    Limiter: limiter,
    Key: func(c *web.Context) (string, error) {
        // Use authenticated identity established by earlier middleware.
        return authenticatedUserID(c), nil
    },
    Cost: func(c *web.Context) (int64, error) { return 2, nil },
})
```

`Key` is required. `Cost` defaults to one. Key examples include an authenticated
user ID, the ID of an already-validated API key, or a client IP resolved by the
application's trusted-proxy policy. Never accept an unvalidated forwarded header
as identity. Prefix keys when sharing one limiter across independent routes.

Denied requests return 429; known positive delays produce `Retry-After` rounded
up to seconds. Key/cost callback errors propagate. Backend errors propagate by
default; `FailOpen: true` requires `OnError` for reporting failures and continues
only while the request context remains live. No optional quota headers are emitted.

```go
custom := ratelimiter.Func(func(ctx context.Context, key string, cost int64) (ratelimiter.Result, error) {
    // Decide atomically in your own service; preserve the Limiter contract.
    return externalAdmission(ctx, key, cost)
})
```

`ratelimitertest.Run` supplies reusable contract checks. Algorithm boundary tests
use deterministic timestamps; shared-driver integration tests use real services.
The sibling driver modules currently use a local `replace` directive while the
new core package is unreleased. Publish core first, then pin its version and
remove those local replacements before publishing the drivers.

## Framework consumers

Auth uses this interface for its IP, identifier, MFA enrollment, and send budgets.
Supply `auth.Options.NewRateLimiter(namespace, policy)` using your selected driver;
auth constructs reusable instances and performs admissions outside its retryable
transactions. The application owns migrations and periodic driver cleanup.
See [auth rate limiting](https://github.com/go-hypercube/hypercube-auth/blob/main/README.md#rate-limiting) for policies and setup.

## Running the backend test matrix

Core tests and the auth example currently require sibling checkouts of
`hypercube-ratelimiter-memory` and `hypercube-ratelimiter-sql`, referenced by the
core module's development replacements. CI checks out that layout for tests and
lint. Pin published driver versions and remove those replacements before release.

Use environment variables to opt into live services; no flags, Docker lifecycle
commands, or custom test runner are required. Memory and temporary-file SQLite
run without external services. A missing service variable skips that integration
suite; a configured but unreachable service fails its readiness check. Each run
uses fresh namespaces, independent clients/pools, bounded operations, and cleanup
limited to its own test data. SQL migrations create shared test tables idempotently;
the tables themselves are left in place. Use a dedicated test database.

Run these commands from the corresponding module directory. Always use
`-count=1` for live checks so Go does not reuse a cached test result.

For the PostgreSQL and MySQL containers exposed on ports 15432 and 13306:

```sh
cd hypercube-ratelimiter-sql
POSTGRES_DSN='postgres://hypercube:localtest@127.0.0.1:15432/hypercube_test?sslmode=disable' \
MYSQL_DSN='hypercube:localtest@tcp(127.0.0.1:13306)/hypercube_test' \
go test -race -count=1 -timeout=2m -v ./...
```

Set just one DSN to run that service plus SQLite. Alternatively export the
variables before running the same `go test` command.

When Redis and Valkey are available, use their actual mapped ports (these examples
use 16379 and 16380):

```sh
# From hypercube-ratelimiter-redis:
REDIS_ADDR=127.0.0.1:16379 go test -race -count=1 -timeout=2m -v ./...

# From hypercube-ratelimiter-valkey:
VALKEY_ADDR=127.0.0.1:16380 go test -race -count=1 -timeout=2m -v ./...
```

From `hypercube-ratelimiter-memory`, run `go test -race -count=1 ./...`.
From `go-hypercube`, run `go test -race -count=1 ./ratelimiter/... ./web/middleware`.

All service suites cover the five algorithms, weighted admission, rejection
without quota consumption, independent identities, oversized and invalid costs,
cancellation, and concurrent admissions split between two independent connections.
Exact timing boundaries and fractional refill are tested separately with the
pure algorithm engine, without sleep-based synchronization.
