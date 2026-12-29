// Package cachetest supplies reusable driver conformance tests.
package cachetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/cache"
)

// LockFixture owns isolated storage and its cleanup for one conformance case.
type LockFixture struct {
	// First acquires and mutates ownership.
	First cache.Locker
	// Second independently observes the same ownership storage.
	Second cache.Locker
	// Expire deterministically expires only the named lock.
	Expire func(string)
	// CheckValueIsolation writes, expires, and deletes ordinary values with the
	// same name while the suite keeps the lock held.
	CheckValueIsolation func(string)
}

// RunLocks tests atomic ownership without synchronization sleeps. Each subtest
// receives fresh storage. Shared drivers should supply independent clients.
func RunLocks(t *testing.T, newFixture func(*testing.T) LockFixture) {
	t.Helper()
	for name, run := range map[string]func(*testing.T, LockFixture){
		"ownership": func(t *testing.T, f LockFixture) {
			t.Helper()
			l := acquire(t, f.First, "key")
			wantAcquireError(t, f.Second, "key", time.Minute, cache.ErrLockHeld)
			must(t, l.Renew(t.Context(), time.Minute))
			wantAcquireError(t, f.Second, "key", time.Minute, cache.ErrLockHeld)
			f.CheckValueIsolation("key")
			wantAcquireError(t, f.Second, "key", time.Minute, cache.ErrLockHeld)
			other := acquire(t, f.Second, "other")
			must(t, other.Release(t.Context()))
			must(t, l.Release(t.Context()))
			must(t, l.Release(t.Context()))
			wantError(t, l.Renew(t.Context(), time.Minute), cache.ErrLockLost)
			replacement := acquire(t, f.Second, "key")
			must(t, l.Release(t.Context()))
			wantAcquireError(t, f.First, "key", time.Minute, cache.ErrLockHeld)
			must(t, replacement.Release(t.Context()))
		},
		"expiry": func(t *testing.T, f LockFixture) {
			t.Helper()
			l := acquire(t, f.First, "key")
			f.Expire("key")
			wantError(t, l.Renew(t.Context(), time.Minute), cache.ErrLockLost)
			wantError(t, l.Release(t.Context()), cache.ErrLockLost)
			replacement := acquire(t, f.Second, "key")
			wantError(t, l.Release(t.Context()), cache.ErrLockLost)
			wantAcquireError(t, f.First, "key", time.Minute, cache.ErrLockHeld)
			wantError(t, l.Renew(t.Context(), time.Minute), cache.ErrLockLost)
			wantAcquireError(t, f.First, "key", time.Minute, cache.ErrLockHeld)
			must(t, replacement.Release(t.Context()))
		},
		"validation": func(t *testing.T, f LockFixture) {
			t.Helper()
			wantAcquireError(t, f.First, "", time.Minute, cache.ErrInvalidLockKey)
			for _, ttl := range []time.Duration{-1, 0, time.Millisecond - 1} {
				wantAcquireError(t, f.First, "key", ttl, cache.ErrInvalidLockTTL)
			}
			l := acquire(t, f.First, "key")
			for _, ttl := range []time.Duration{-1, 0, time.Millisecond - 1} {
				wantError(t, l.Renew(t.Context(), ttl), cache.ErrInvalidLockTTL)
			}
			wantAcquireError(t, f.Second, "key", time.Minute, cache.ErrLockHeld)
			must(t, l.Release(t.Context()))
			l, err := f.First.Lock(t.Context(), "minimum", time.Millisecond)
			must(t, err)
			if l == nil {
				t.Fatal("successful acquisition returned nil")
			}
		},
		"cancellation": func(t *testing.T, f LockFixture) {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			l, err := f.First.Lock(ctx, "key", time.Minute)
			wantError(t, err, context.Canceled)
			if l != nil {
				t.Fatal("canceled acquisition returned handle")
			}
			l = acquire(t, f.Second, "key")
			wantError(t, l.Renew(ctx, time.Minute), context.Canceled)
			wantError(t, l.Release(ctx), context.Canceled)
			wantAcquireError(t, f.First, "key", time.Minute, cache.ErrLockHeld)
			must(t, l.Release(t.Context()))
		},
		"concurrent": func(t *testing.T, f LockFixture) {
			t.Helper()
			const workers = 16
			start := make(chan struct{})
			results := make(chan error, workers)
			handles := make(chan cache.Lock, workers)
			var wg sync.WaitGroup
			for i := range workers {
				wg.Go(func() {
					<-start
					store := f.First
					if i%2 != 0 {
						store = f.Second
					}
					l, err := store.Lock(t.Context(), "key", time.Minute)
					results <- err
					handles <- l
				})
			}
			close(start)
			wg.Wait()
			close(results)
			close(handles)
			wins := 0
			for err := range results {
				if err == nil {
					wins++
				} else {
					wantError(t, err, cache.ErrLockHeld)
				}
			}
			if wins != 1 {
				t.Fatalf("winners = %d, want 1", wins)
			}
			for l := range handles {
				if l != nil {
					must(t, l.Release(t.Context()))
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) { run(t, newFixture(t)) })
	}
}

// acquire requires a successful acquisition with a usable handle.
func acquire(t *testing.T, store cache.Locker, key string) cache.Lock {
	t.Helper()
	l, err := store.Lock(t.Context(), key, time.Minute)
	must(t, err)
	if l == nil {
		t.Fatal("successful acquisition returned nil")
	}
	return l
}

// wantAcquireError requires a nil handle and a distinguishable acquisition error.
func wantAcquireError(t *testing.T, store cache.Locker, key string, ttl time.Duration, target error) {
	t.Helper()
	l, err := store.Lock(t.Context(), key, ttl)
	wantError(t, err, target)
	if l != nil {
		t.Fatal("failed acquisition returned handle")
	}
}

// must fails a case on unexpected errors.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// wantError checks wrapped sentinel and context errors.
func wantError(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
}
