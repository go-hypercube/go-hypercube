package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/stretchr/testify/require"
)

// accountLockJob demonstrates business-resource coordination through job.App.Cache.
type accountLockJob struct {
	// ttl bounds each explicitly renewed section.
	ttl time.Duration
	// apply performs work, calling checkpoint before each protected external effect.
	apply func(context.Context, func() error) error
}

// newAccountLockJob validates configuration before the job is registered.
func newAccountLockJob(ttl time.Duration, apply func(context.Context, func() error) error) (*accountLockJob, error) {
	if ttl < time.Millisecond {
		return nil, cache.ErrInvalidLockTTL
	}
	if apply == nil {
		return nil, job.ErrNilJob
	}
	return &accountLockJob{ttl: ttl, apply: apply}, nil
}

// Name identifies the example job without introducing a new job interface.
func (*accountLockJob) Name() string { return "account-update" }

// MaxAttempts uses the existing attempt budget for contention and ownership loss.
func (*accountLockJob) MaxAttempts() int { return 2 }

// Backoff uses the existing retry path without a new worker-level lock.
func (*accountLockJob) Backoff(int) time.Duration { return time.Millisecond }

// Handle scopes ownership by account, independent of the queue delivery identifier.
func (j *accountLockJob) Handle(ctx context.Context, scope *job.App, payload []byte) (err error) {
	if scope.Cache == nil {
		return fmt.Errorf("account job requires configured cache")
	}
	if len(payload) == 0 {
		return cache.ErrInvalidLockKey
	}
	lock, err := scope.Cache.Lock(ctx, "example:account:"+string(payload), j.ttl)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if releaseErr := lock.Release(cleanup); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}()
	return j.apply(ctx, func() error { return lock.Renew(ctx, j.ttl) })
}

// renewalFailureCache supplies a failed renewal while retaining real ownership cleanup.
type renewalFailureCache struct {
	// Cache delegates ordinary cache operations and acquisition storage.
	cache.Cache
}

// Lock wraps a real acquisition to exercise the example's renewal failure path.
func (c renewalFailureCache) Lock(ctx context.Context, key string, ttl time.Duration) (cache.Lock, error) {
	l, err := c.Cache.Lock(ctx, key, ttl)
	if err != nil {
		return nil, err
	}
	return renewalFailureLock{Lock: l}, nil
}

// renewalFailureLock retains release but reports lost ownership at checkpoints.
type renewalFailureLock struct {
	// Lock supplies real owner-safe cleanup.
	cache.Lock
}

// Renew models a backend reporting ownership loss.
func (renewalFailureLock) Renew(context.Context, time.Duration) error { return cache.ErrLockLost }

// TestJobCacheLockExample proves resource exclusion and existing retry behavior.
func TestJobCacheLockExample(t *testing.T) {
	a, _ := newMockApp(t, "")
	store := a.cache
	scope := &job.App{Cache: store}
	_, err := newAccountLockJob(0, func(context.Context, func() error) error { return nil })
	require.ErrorIs(t, err, cache.ErrInvalidLockTTL)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	started := make(chan struct{})
	finish := make(chan struct{})
	result := make(chan error, 1)
	owner, err := newAccountLockJob(time.Minute, func(ctx context.Context, checkpoint func() error) error {
		close(started)
		select {
		case <-finish:
		case <-ctx.Done():
			return ctx.Err()
		}
		return checkpoint()
	})
	require.NoError(t, err)
	wg.Go(func() { result <- owner.Handle(ctx, scope, []byte("one")) })
	<-started
	contender, err := newAccountLockJob(time.Minute, func(context.Context, func() error) error { return nil })
	require.NoError(t, err)
	require.ErrorIs(t, contender.Handle(t.Context(), scope, []byte("one")), cache.ErrLockHeld)
	require.NoError(t, contender.Handle(t.Context(), scope, []byte("two")))
	close(finish)
	require.NoError(t, <-result)
	require.NoError(t, contender.Handle(t.Context(), scope, []byte("one")))
	protected := false
	renewer, err := newAccountLockJob(time.Minute, func(_ context.Context, checkpoint func() error) error {
		if err := checkpoint(); err != nil {
			return err
		}
		protected = true
		return nil
	})
	require.NoError(t, err)
	require.ErrorIs(t, renewer.Handle(t.Context(), &job.App{Cache: renewalFailureCache{Cache: store}}, []byte("one")), cache.ErrLockLost)
	require.False(t, protected)
	for _, panicWork := range []bool{false, true} {
		failing, err := newAccountLockJob(time.Minute, func(ctx context.Context, _ func() error) error {
			if panicWork {
				panic("work panic")
			}
			return context.Canceled
		})
		require.NoError(t, err)
		if panicWork {
			require.Panics(t, func() { _ = failing.Handle(t.Context(), scope, []byte("one")) })
		} else {
			require.ErrorIs(t, failing.Handle(t.Context(), scope, []byte("one")), context.Canceled)
		}
		require.NoError(t, contender.Handle(t.Context(), scope, []byte("one")))
	}
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprint("retry lost=", lost), func(t *testing.T) {
			a, _ := newMockApp(t, "")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			q := &workerQueue{stop: cancel}
			a.queue = q
			if lost {
				a.cache = renewalFailureCache{Cache: a.cache}
			} else {
				l, err := a.cache.Lock(ctx, "example:account:one", time.Minute)
				require.NoError(t, err)
				defer func() { require.NoError(t, l.Release(context.Background())) }()
			}
			j, err := newAccountLockJob(time.Minute, func(_ context.Context, checkpoint func() error) error { return checkpoint() })
			require.NoError(t, err)
			require.NoError(t, a.RegisterJob(j))
			require.NoError(t, q.Push(ctx, &queue.Message{Namespace: hostAppNamespace, JobName: j.Name(), Payload: []byte("one"), VisibilityTimeout: time.Minute}))
			require.NoError(t, a.Worker(ctx, WorkerOptions{QueueName: "default", Concurrency: 1}))
			require.Len(t, q.retried, 1)
			require.Len(t, q.dead, 1)
			require.Empty(t, q.acked)
			require.Equal(t, 2, q.dead[0].Attempt)
		})
	}
}

// countingLockCache observes only explicit resource acquisitions.
type countingLockCache struct {
	// Cache delegates the actual lock and value behavior.
	cache.Cache
	// acquisitions counts lock calls on this fixture.
	acquisitions int
}

// Lock records explicit cache lock requests without altering queue leases.
func (c *countingLockCache) Lock(ctx context.Context, key string, ttl time.Duration) (cache.Lock, error) {
	c.acquisitions++
	return c.Cache.Lock(ctx, key, ttl)
}

// TestJobCacheLockExampleOrdinaryAndCanceled proves ordinary deliveries acquire
// no extra lock, and canceled protected work still releases its resource.
func TestJobCacheLockExampleOrdinaryAndCanceled(t *testing.T) {
	a, _ := newMockApp(t, "")
	store := &countingLockCache{Cache: a.cache}
	a.cache = store
	q := &workerQueue{}
	a.queue = q
	require.NoError(t, a.RegisterJob(&workerJob{name: "ordinary", handle: func(context.Context, *job.App, []byte) error { return nil }}))
	a.processMessage(t.Context(), &queue.Message{Namespace: hostAppNamespace, JobName: "ordinary", Attempt: 1, VisibilityTimeout: time.Minute})
	require.Zero(t, store.acquisitions)
	require.Len(t, q.acked, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	j, err := newAccountLockJob(time.Minute, func(ctx context.Context, _ func() error) error { cancel(); return ctx.Err() })
	require.NoError(t, err)
	require.ErrorIs(t, j.Handle(ctx, &job.App{Cache: store}, []byte("one")), context.Canceled)
	l, err := store.Lock(t.Context(), "example:account:one", time.Minute)
	require.NoError(t, err)
	require.NoError(t, l.Release(t.Context()))
	require.Error(t, j.Handle(t.Context(), &job.App{}, []byte("one")))
}
