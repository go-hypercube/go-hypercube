package cache

import (
	"context"
	"time"
)

// Locker atomically acquires named, expiring ownership independently of cached
// values. Memory stores coordinate one instance; shared stores coordinate clients.
type Locker interface {
	// Lock attempts immediate acquisition. Names must be nonempty and TTL at
	// least one millisecond. Contention returns ErrLockHeld and a nil handle.
	// Cancellation and uncertain I/O results grant no permission to execute work.
	Lock(ctx context.Context, key string, ttl time.Duration) (Lock, error)
}

// Lock represents one acquisition. Its methods are safe for concurrent use and
// create no background goroutines. Callers explicitly renew long work and stop
// protected work if ownership is lost. Cancellation does not release ownership.
type Lock interface {
	// Renew resets expiry from backend application time, requiring the same live
	// owner and a TTL of at least one millisecond. It never revives ownership.
	// Missing, expired, released, or replaced ownership returns ErrLockLost.
	Renew(ctx context.Context, ttl time.Duration) error

	// Release removes only this acquisition's live ownership. Missing, expired,
	// or replaced ownership returns ErrLockLost. After confirmed release it is
	// idempotent. I/O failures do not confirm release. Use a fresh bounded cleanup
	// context when the protected work's context has been canceled.
	Release(ctx context.Context) error
}
