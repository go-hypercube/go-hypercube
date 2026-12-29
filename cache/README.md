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
