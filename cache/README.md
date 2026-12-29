# Cache locks

`Locker.Lock(ctx, key, ttl)` attempts immediate ownership; contention returns
`ErrLockHeld` and no handle. Names must be nonempty and TTLs at least 1ms.
A lock is separate from ordinary cache entries with the same logical name.

`Lock.Renew` resets live ownership's expiry from backend application time.
`Lock.Release` removes only the same live acquisition. Both reject missing,
expired, or replaced ownership with `ErrLockLost`. Repeated confirmed release
succeeds; renewal after release fails. Transport errors retain their cause and
never grant permission to execute work. Handles are safe for concurrent use.

Memory locks coordinate a single cache instance. Redis, Valkey, and SQL locks
coordinate clients sharing a backend and scope. Reserve physical lock prefixes;
include deployment scope in logical names. Cache failover, eviction, or restart
can lose ownership records. Use transactional or idempotent effects where needed.

Callers own renewal checkpoints and must stop work on renewal failure. No lock
operation starts background work. Cancellation does not release ownership; defer
release using a fresh bounded context, including on error or panic. Expiry permits
recovery after crashes but cannot forcibly stop arbitrary code.

## Manual job use

Jobs use their existing `job.App.Cache`; cache configuration is optional, so
validate it before registering jobs requiring locks. Scope the key to the business
resource (for example `billing:account:<id>`), rather than to a message ID:

```go
lock, err := app.Cache.Lock(ctx, "billing:account:"+accountID, time.Minute)
if err != nil {
    return err
}
defer func() {
    cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
    defer cancel()
    if err := lock.Release(cleanup); err != nil {
        app.Logger.Error("release account lock", "err", err)
    }
}()
// Perform a bounded section, then renew before the next protected effect.
if err := lock.Renew(ctx, time.Minute); err != nil {
    return err
}
```

Return `ErrLockHeld` or `ErrLockLost` through the normal job handler result. They
consume attempts using the job's existing retry policy, including dead-lettering
on exhaustion. Ordinary jobs take no additional cache lock. Delivery visibility
renewal and owner-safe queue settlement remain independent of resource ownership.
A durable side effect still needs its own idempotency or transaction strategy.

## Scheduled work

Set `scheduler.JobConfig.Lock` to `&scheduler.LockConfig{Cache: store, TTL:
time.Minute}` to coordinate callback overlap. The default key length-encodes the
namespace and name; UUIDs never affect it. An explicit Key overrides this scope.
The registration copies and validates this configuration, including typed-nil
caches and the 1ms minimum TTL.

Acquisition is bounded by the parent context and min(TTL, 5 seconds). The callback
gets a conservative deadline measured from acquisition-request start. It must
observe cancellation. Local expiry reports `ErrLockLost` even if the callback
returns nil. No automatic renewal or backend polling is provided; ownership loss
before the local deadline is detected on an ownership-checked operation, including
release. Cleanup always uses a fresh 5-second context. Cleanup transport errors are
logged separately; confirmed ownership loss makes the callback fail. Panics still
follow gocron's existing behavior, with deferred lock cleanup.

Contention skips the callback and reaches existing gocron error listeners.
Managed lock registrations disable native distributed locking to avoid taking a
second lock. `scheduler.NewCacheLocker` also adapts caches to native gocron locker
options, but native gocron does not pass a lock-derived context to callbacks and
gives its elector precedence. Use managed registrations for TTL cancellation.

For `ScheduleDispatch`, the lock spans enqueueing only. Subsequent worker execution
uses the queue delivery lease, and can explicitly take a resource lock as above.
A trigger after release may enqueue again: overlap exclusion does not provide
once-per-occurrence dispatch or durable effect deduplication.
