package cachetest_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/cache/cachetest"
)

// referenceStore is a controlled fixture for testing the conformance suite itself.
type referenceStore struct {
	// mu serializes ownership transitions.
	mu sync.Mutex
	// owners contains currently live acquisitions.
	owners map[string]*referenceLock
}

// referenceLock identifies one acquisition in the reference fixture.
type referenceLock struct {
	// store owns the acquisition.
	store *referenceStore
	// key names the protected resource.
	key string
	// released records confirmed release.
	released bool
}

// Lock validates and atomically acquires reference ownership.
func (s *referenceStore) Lock(ctx context.Context, key string, ttl time.Duration) (cache.Lock, error) {
	if key == "" {
		return nil, cache.ErrInvalidLockKey
	}
	if ttl < time.Millisecond {
		return nil, cache.ErrInvalidLockTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.owners[key] != nil {
		return nil, cache.ErrLockHeld
	}
	l := &referenceLock{store: s, key: key}
	s.owners[key] = l
	return l, nil
}

// Renew checks live reference ownership.
func (l *referenceLock) Renew(ctx context.Context, ttl time.Duration) error {
	if ttl < time.Millisecond {
		return cache.ErrInvalidLockTTL
	}
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.store.owners[l.key] != l || l.released {
		return cache.ErrLockLost
	}
	return nil
}

// Release removes only reference ownership belonging to this acquisition.
func (l *referenceLock) Release(ctx context.Context) error {
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	if l.released {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.store.owners[l.key] != l {
		return cache.ErrLockLost
	}
	delete(l.store.owners, l.key)
	l.released = true
	return nil
}

// TestRunLocks verifies the reusable suite against controlled reference ownership.
func TestRunLocks(t *testing.T) {
	cachetest.RunLocks(t, func(t *testing.T) cachetest.LockFixture {
		t.Helper()
		s := &referenceStore{owners: make(map[string]*referenceLock)}
		return cachetest.LockFixture{First: s, Second: s, Expire: func(key string) { s.mu.Lock(); delete(s.owners, key); s.mu.Unlock() }, CheckValueIsolation: func(string) {}}
	})
}
