package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-co-op/gocron/v2"
	"github.com/go-hypercube/go-hypercube/cache"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	"github.com/stretchr/testify/require"
)

// lockStore overrides acquisition while keeping ordinary cache operations delegated.
type lockStore struct {
	// Cache supplies the unrelated value methods.
	cache.Cache
	// acquire controls acquisition and timing within each test.
	acquire func(context.Context, string, time.Duration) (cache.Lock, error)
}

// Lock delegates to the test's backend operation.
func (s *lockStore) Lock(ctx context.Context, key string, ttl time.Duration) (cache.Lock, error) {
	return s.acquire(ctx, key, ttl)
}

// callbackLock exposes observable ownership operations without external I/O.
type callbackLock struct {
	// renew controls explicit renewal.
	renew func(context.Context, time.Duration) error
	// release controls cleanup.
	release func(context.Context) error
}

// Renew forwards the fixture's renewal result.
func (l *callbackLock) Renew(ctx context.Context, ttl time.Duration) error { return l.renew(ctx, ttl) }

// Release forwards the fixture's cleanup result.
func (l *callbackLock) Release(ctx context.Context) error { return l.release(ctx) }

// TestScheduledCacheLock verifies exclusion, cleanup, and panic propagation.
func TestScheduledCacheLock(t *testing.T) {
	c := memorycache.New()
	defer func() { require.NoError(t, c.Shutdown(context.Background())) }()
	config := LockConfig{Cache: c, Key: "key", TTL: time.Minute}
	ran := false
	err := runCacheLocked(t.Context(), config, func(ctx context.Context) error {
		ran = true
		return runCacheLocked(ctx, config, func(context.Context) error { t.Error("contender ran"); return nil })
	})
	require.True(t, ran)
	require.ErrorIs(t, err, cache.ErrLockHeld)
	require.NoError(t, runCacheLocked(t.Context(), config, func(context.Context) error { return nil }))
	require.Panics(t, func() {
		_ = runCacheLocked(t.Context(), config, func(context.Context) error { panic("callback panic") })
	})
	require.NoError(t, runCacheLocked(t.Context(), config, func(context.Context) error { return nil }))
}

// TestScheduledCacheLockLoss exercises local deadlines and cleanup in virtual time.
func TestScheduledCacheLockLoss(t *testing.T) {
	for _, scenario := range []string{"ttl", "late", "canceled", "release lost", "release io", "cleanup timeout", "acquire timeout"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				released := false
				ran := false
				h := &callbackLock{release: func(ctx context.Context) error {
					released = true
					require.NoError(t, ctx.Err())
					deadline, ok := ctx.Deadline()
					require.True(t, ok)
					require.LessOrEqual(t, time.Until(deadline), 5*time.Second)
					if scenario == "release lost" {
						return cache.ErrLockLost
					}
					if scenario == "release io" {
						return errors.New("offline")
					}
					if scenario == "cleanup timeout" {
						<-ctx.Done()
						return ctx.Err()
					}
					return nil
				}}
				store := &lockStore{acquire: func(ctx context.Context, _ string, _ time.Duration) (cache.Lock, error) {
					if scenario == "acquire timeout" {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					if scenario == "late" {
						time.Sleep(2 * time.Second)
					}
					return h, nil
				}}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if scenario == "canceled" {
					cancel()
				}
				err := runCacheLocked(ctx, LockConfig{Cache: store, Key: "key", TTL: time.Second}, func(ctx context.Context) error {
					ran = true
					if scenario == "ttl" {
						<-ctx.Done()
						require.ErrorIs(t, context.Cause(ctx), cache.ErrLockLost)
					}
					return nil
				})
				switch scenario {
				case "ttl", "late", "release lost":
					require.ErrorIs(t, err, cache.ErrLockLost)
				case "canceled":
					require.ErrorIs(t, err, context.Canceled)
				case "acquire timeout":
					require.ErrorIs(t, err, context.DeadlineExceeded)
				default:
					require.NoError(t, err)
				}
				if scenario == "late" || scenario == "canceled" || scenario == "acquire timeout" {
					require.False(t, ran)
				} else {
					require.True(t, ran)
				}
				if scenario != "acquire timeout" && scenario != "canceled" {
					require.True(t, released)
				}
			})
		})
	}
}

// TestScheduledCacheLockKeys checks stable keys, copied config, and validation.
func TestScheduledCacheLockKeys(t *testing.T) {
	require.NotEqual(t, cacheLockKey("a", "bc"), cacheLockKey("ab", "c"))
	require.NotEqual(t, cacheLockKey("a:b", "c"), cacheLockKey("a", "b:c"))
	sc, err := New()
	require.NoError(t, err)
	defer func() { require.NoError(t, sc.Shutdown()) }()
	var typedNil *lockStore
	for _, config := range []*LockConfig{{TTL: time.Second}, {Cache: typedNil, TTL: time.Second}, {Cache: &lockStore{}, TTL: 0}} {
		_, err = sc.Schedule("0 0 1 1 *", func(context.Context) error { return nil }, JobConfig{Name: "name", Namespace: "ns", Lock: config})
		require.Error(t, err)
	}
}

// TestNativeCacheLocker checks stable native keys and bounded independent unlock.
func TestNativeCacheLocker(t *testing.T) {
	c := memorycache.New()
	defer func() { require.NoError(t, c.Shutdown(context.Background())) }()
	first, err := NewCacheLocker(c, "ns", time.Minute)
	require.NoError(t, err)
	second, err := NewCacheLocker(c, "ns", time.Minute)
	require.NoError(t, err)
	l, err := first.Lock(t.Context(), "task")
	require.NoError(t, err)
	other, err := second.Lock(t.Context(), "task")
	require.Nil(t, other)
	require.ErrorIs(t, err, cache.ErrLockHeld)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.NoError(t, l.Unlock(ctx))
	other, err = second.Lock(t.Context(), "task")
	require.NoError(t, err)
	require.NoError(t, other.Unlock(ctx))
	_, err = NewCacheLocker(nil, "ns", time.Second)
	require.Error(t, err)
	_, err = NewCacheLocker(c, "", time.Second)
	require.ErrorIs(t, err, ErrEmptyNamespace)
}

// TestScheduledCacheLockNativePrecedence proves managed registration disables native locking.
func TestScheduledCacheLockNativePrecedence(t *testing.T) {
	c := memorycache.New()
	defer func() { require.NoError(t, c.Shutdown(context.Background())) }()
	var nativeCalls atomic.Int32
	native := nativeCountLocker{calls: &nativeCalls}
	sc, err := New(gocron.WithDistributedLocker(native))
	require.NoError(t, err)
	defer func() { require.NoError(t, sc.Shutdown()) }()
	done := make(chan struct{}, 1)
	config := &LockConfig{Cache: c, TTL: time.Minute}
	scheduled, err := sc.Schedule("0 0 1 1 *", func(context.Context) error { done <- struct{}{}; return nil }, JobConfig{Name: "task", Namespace: "ns", Lock: config, Options: []gocron.JobOption{gocron.WithDisabledDistributedJobLocker(false)}})
	require.NoError(t, err)
	config.Cache = nil
	config.TTL = 0
	sc.Start()
	require.NoError(t, scheduled.RunNow())
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("callback never ran")
	}
	require.Zero(t, nativeCalls.Load())
}

// nativeCountLocker counts native acquisitions for option precedence tests.
type nativeCountLocker struct {
	// calls records native lock use.
	calls *atomic.Int32
}

// Lock reports unwanted native acquisition.
func (l nativeCountLocker) Lock(context.Context, string) (gocron.Lock, error) {
	l.calls.Add(1)
	return nil, cache.ErrLockHeld
}

// TestScheduledCacheLockLifecycle checks removal and shutdown release a canceled
// callback's ownership using a fresh cleanup context.
func TestScheduledCacheLockLifecycle(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(fmt.Sprint("shutdown=", shutdown), func(t *testing.T) {
			c := memorycache.New()
			defer func() { require.NoError(t, c.Shutdown(context.Background())) }()
			sc, err := New()
			require.NoError(t, err)
			stopped := false
			defer func() {
				if !stopped {
					require.NoError(t, sc.Shutdown())
				}
			}()
			started := make(chan struct{})
			released := make(chan error, 1)
			store := &lockStore{Cache: c, acquire: func(ctx context.Context, key string, ttl time.Duration) (cache.Lock, error) {
				l, err := c.Lock(ctx, key, ttl)
				if err != nil {
					return nil, err
				}
				return &callbackLock{release: func(ctx context.Context) error {
					require.NoError(t, ctx.Err())
					err := l.Release(ctx)
					released <- err
					return err
				}}, nil
			}}
			j, err := sc.Schedule("0 0 1 1 *", func(ctx context.Context) error { close(started); <-ctx.Done(); return ctx.Err() }, JobConfig{Name: "task", Namespace: "ns", Lock: &LockConfig{Cache: store, TTL: time.Minute, Key: "key"}})
			require.NoError(t, err)
			sc.Start()
			require.NoError(t, j.RunNow())
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if shutdown {
				require.NoError(t, sc.Shutdown())
				stopped = true
			} else {
				require.NoError(t, sc.RemoveJob(j.ID()))
			}
			select {
			case err := <-released:
				require.NoError(t, err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			l, err := c.Lock(ctx, "key", time.Minute)
			require.NoError(t, err)
			require.NoError(t, l.Release(ctx))
		})
	}
}

// TestNativeCacheLockerContext documents that native adapters do not cancel the
// caller context when ownership expires; managed registrations supply that scope.
func TestNativeCacheLockerContext(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(logger)
	defer func() { require.Contains(t, logs.String(), "native scheduled cache lock ownership lost") }()
	synctest.Test(t, func(t *testing.T) {
		c := memorycache.New()
		defer func() { require.NoError(t, c.Shutdown(context.Background())) }()
		adapter, err := NewCacheLocker(c, "ns", time.Second)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		l, err := adapter.Lock(ctx, "task")
		require.NoError(t, err)
		time.Sleep(2 * time.Second)
		require.NoError(t, ctx.Err())
		require.ErrorIs(t, l.Unlock(ctx), cache.ErrLockLost)
	})
}

// TestNativeCacheLockerAcquisitionTimeout bounds even a long configured TTL.
func TestNativeCacheLockerAcquisitionTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &lockStore{acquire: func(ctx context.Context, _ string, _ time.Duration) (cache.Lock, error) {
			deadline, ok := ctx.Deadline()
			require.True(t, ok)
			require.Equal(t, 5*time.Second, time.Until(deadline))
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		adapter, err := NewCacheLocker(store, "ns", time.Minute)
		require.NoError(t, err)
		l, err := adapter.Lock(t.Context(), "task")
		require.Nil(t, l)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

// startupContext permits deterministic cancellation or clock advancement while
// the callback's execution context is being created.
type startupContext struct {
	// Context retains cancellation and values from the real parent.
	context.Context
	// onDeadline runs when the deadline is queried.
	onDeadline func()
	// deadline optionally supplies a parent deadline whose timer is pending.
	deadline time.Time
}

// Deadline exposes the controlled startup boundary.
func (c startupContext) Deadline() (time.Time, bool) {
	c.onDeadline()
	if !c.deadline.IsZero() {
		return c.deadline, true
	}
	return c.Context.Deadline()
}

// TestScheduledCacheLockStartup rechecks cancellation and expiry after setup.
func TestScheduledCacheLockStartup(t *testing.T) {
	for _, scenario := range []string{"canceled", "expired", "pending parent timer"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent, cancel := context.WithCancel(t.Context())
				defer cancel()
				acquired := false
				triggered := false
				ran := false
				released := 0
				ctx := startupContext{Context: parent, onDeadline: func() {
					if acquired && !triggered {
						triggered = true
						switch scenario {
						case "canceled":
							cancel()
						case "expired":
							time.Sleep(2 * time.Second)
						}
					}
				}}
				if scenario == "pending parent timer" {
					ctx.deadline = time.Now().Add(50 * time.Millisecond)
				}
				store := &lockStore{acquire: func(context.Context, string, time.Duration) (cache.Lock, error) {
					acquired = true
					if scenario == "pending parent timer" {
						time.Sleep(100 * time.Millisecond)
					}
					return &callbackLock{release: func(context.Context) error { released++; return nil }}, nil
				}}
				err := runCacheLocked(ctx, LockConfig{Cache: store, TTL: time.Second, Key: "key"}, func(context.Context) error { ran = true; return nil })
				require.False(t, ran)
				require.Equal(t, 1, released)
				switch scenario {
				case "canceled":
					require.ErrorIs(t, err, context.Canceled)
				case "expired":
					require.ErrorIs(t, err, cache.ErrLockLost)
				default:
					require.ErrorIs(t, err, context.DeadlineExceeded)
				}
			})
		})
	}
}
