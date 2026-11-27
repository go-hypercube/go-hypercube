package app

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/stretchr/testify/require"
)

type renewalQueue struct {
	*contextQueue
	extend func(context.Context, time.Duration, *queue.Message) error
	ack    func()
}

func (q *renewalQueue) Ack(ctx context.Context, msgs ...*queue.Message) error {
	if q.ack != nil {
		q.ack()
	}
	return q.contextQueue.Ack(ctx, msgs...)
}

func (q *renewalQueue) ExtendVisibility(ctx context.Context, d time.Duration, msg *queue.Message) error {
	return q.extend(ctx, d, msg)
}

func TestExplicitRenewalExecution(t *testing.T) {
	for _, mode := range []string{"no renewal", "success", "failure", "lost", "unsupported", "slow", "caller canceled", "hard cap"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started := time.Now()
				msg := &queue.Message{ID: "delivery", VisibilityTimeout: 30 * time.Second, DriverData: "token"}
				calls := 0
				backendErr := errors.New("backend unavailable")
				q := &renewalQueue{contextQueue: &contextQueue{}, extend: func(ctx context.Context, d time.Duration, got *queue.Message) error {
					calls++
					require.Same(t, msg, got)
					require.Equal(t, 30*time.Second, d)
					switch mode {
					case "failure":
						return backendErr
					case "lost":
						return fmt.Errorf("stale: %w", queue.ErrNotFound)
					case "slow":
						<-ctx.Done()
						// Even a late success must not revive execution.
						return nil
					}
					return nil
				}}
				var driver queue.Queue = q
				if mode == "unsupported" {
					driver = q.contextQueue
				}
				a := newJobAttempt(t.Context(), driver, msg, started, time.Minute, 24*time.Second)
				defer a.close()
				deadline, ok := a.ctx.Deadline()
				require.True(t, ok)
				require.Equal(t, started.Add(time.Minute), deadline)
				// Advance fake time to a progress checkpoint, not to synchronize goroutines.
				time.Sleep(20 * time.Second)
				synctest.Wait()
				if mode != "no renewal" {
					ctx := context.Background()
					if mode == "caller canceled" {
						canceled, cancel := context.WithCancel(ctx)
						cancel()
						ctx = canceled
					}
					err := a.extendVisibility(ctx)
					switch mode {
					case "failure":
						require.ErrorIs(t, err, backendErr)
					case "lost":
						require.ErrorIs(t, err, queue.ErrNotFound)
						require.ErrorIs(t, context.Cause(a.ctx), queue.ErrNotFound)
						return
					case "unsupported":
						require.ErrorIs(t, err, job.ErrVisibilityExtensionUnavailable)
					case "slow":
						require.Error(t, err)
					case "caller canceled":
						require.ErrorIs(t, err, context.Canceled)
					default:
						require.NoError(t, err)
					}
				}
				if mode == "hard cap" {
					time.Sleep(20 * time.Second)
					require.NoError(t, a.extendVisibility(context.Background()))
					time.Sleep(15 * time.Second)
					require.NoError(t, a.extendVisibility(context.Background()))
					require.Equal(t, deadline, func() time.Time { d, _ := a.ctx.Deadline(); return d }())
				}
				<-a.ctx.Done()
				want := 24 * time.Second
				if mode == "success" {
					want = 44 * time.Second
				}
				if mode == "hard cap" {
					want = time.Minute
				}
				require.Equal(t, want, time.Since(started))
				require.ErrorIs(t, context.Cause(a.ctx), context.DeadlineExceeded)
				require.Equal(t, 30*time.Second, msg.VisibilityTimeout)
				require.Equal(t, "token", msg.DriverData)
				if mode == "no renewal" || mode == "unsupported" || mode == "caller canceled" {
					require.Zero(t, calls)
				}
				require.Error(t, a.extendVisibility(context.Background()))
			})
		})
	}
}

func TestRenewalLatencyDoesNotGrantExtraTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		q := &renewalQueue{contextQueue: &contextQueue{}, extend: func(context.Context, time.Duration, *queue.Message) error {
			time.Sleep(2 * time.Second)
			return nil
		}}
		a := newJobAttempt(t.Context(), q, &queue.Message{VisibilityTimeout: 30 * time.Second}, started, time.Minute, 24*time.Second)
		defer a.close()
		time.Sleep(20 * time.Second)
		require.NoError(t, a.extendVisibility(context.Background()))
		<-a.ctx.Done()
		require.Equal(t, 44*time.Second, time.Since(started))
	})
}

func TestRenewalsSerializeAndCloseDrains(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{}, 2)
		release := make(chan struct{})
		exited := make(chan struct{}, 2)
		calls := 0
		q := &renewalQueue{contextQueue: &contextQueue{}, extend: func(ctx context.Context, _ time.Duration, _ *queue.Message) error {
			calls++
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			exited <- struct{}{}
			return ctx.Err()
		}}
		a := newJobAttempt(t.Context(), q, &queue.Message{VisibilityTimeout: 30 * time.Second}, time.Now(), time.Minute, 24*time.Second)
		results := make(chan error, 2)
		go func() { results <- a.extendVisibility(context.Background()) }()
		<-entered
		go func() { results <- a.extendVisibility(context.Background()) }()
		synctest.Wait()
		require.Equal(t, 1, calls)
		a.close()
		<-exited
		require.Error(t, <-results)
		require.Error(t, <-results)
		require.Equal(t, 1, calls)
		require.ErrorIs(t, a.extendVisibility(context.Background()), queue.ErrNotFound)
	})
}

func TestJobScopeRenewalAndSettlement(t *testing.T) {
	a, _ := newMockApp(t, "postgres")
	calls := 0
	q := &renewalQueue{contextQueue: &contextQueue{}, extend: func(context.Context, time.Duration, *queue.Message) error { calls++; return nil }}
	a.queue = q
	var retained *job.App
	require.NoError(t, a.RegisterJob(&workerJob{name: "renew", handle: func(ctx context.Context, scope *job.App, _ []byte) error {
		retained = scope
		return scope.ExtendVisibility(ctx)
	}}))
	a.processMessage(t.Context(), &queue.Message{Namespace: hostAppNamespace, JobName: "renew", VisibilityTimeout: 30 * time.Second})
	require.Equal(t, 1, calls)
	require.True(t, q.acked)
	require.ErrorIs(t, retained.ExtendVisibility(context.Background()), queue.ErrNotFound)
	require.Equal(t, 1, calls)
}

func TestTransientRenewalCanBeRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		q := &renewalQueue{contextQueue: &contextQueue{}, extend: func(context.Context, time.Duration, *queue.Message) error {
			calls++
			if calls == 1 {
				return errors.New("temporary outage")
			}
			return nil
		}}
		started := time.Now()
		a := newJobAttempt(t.Context(), q, &queue.Message{VisibilityTimeout: 30 * time.Second}, started, time.Minute, 24*time.Second)
		defer a.close()
		time.Sleep(20 * time.Second)
		require.Error(t, a.extendVisibility(context.Background()))
		require.NoError(t, a.ctx.Err())
		time.Sleep(time.Second)
		require.NoError(t, a.extendVisibility(context.Background()))
		<-a.ctx.Done()
		require.Equal(t, 45*time.Second, time.Since(started))
	})
}

func TestSettlementWaitsForRenewal(t *testing.T) {
	a, _ := newMockApp(t, "postgres")
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		finished := make(chan struct{})
		result := make(chan error, 1)
		q := &renewalQueue{contextQueue: &contextQueue{}, extend: func(ctx context.Context, _ time.Duration, _ *queue.Message) error {
			close(entered)
			<-ctx.Done()
			// Simulate backend cancellation cleanup before relinquishing msg.
			time.Sleep(time.Second)
			close(finished)
			return ctx.Err()
		}}
		q.ack = func() {
			select {
			case <-finished:
			default:
				t.Error("settlement overtook renewal cleanup")
			}
		}
		a.queue = q
		require.NoError(t, a.RegisterJob(&workerJob{name: "renew", handle: func(_ context.Context, scope *job.App, _ []byte) error {
			go func() { result <- scope.ExtendVisibility(context.Background()) }()
			<-entered
			return nil
		}}))
		a.processMessage(t.Context(), &queue.Message{Namespace: hostAppNamespace, JobName: "renew", VisibilityTimeout: 30 * time.Second})
		require.True(t, q.acked)
		select {
		case <-finished:
		default:
			t.Fatal("settlement overtook renewal cleanup")
		}
		require.Error(t, <-result)
	})
}

func TestConcurrentRenewalsBothComplete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		active, calls := 0, 0
		q := &renewalQueue{contextQueue: &contextQueue{}, extend: func(context.Context, time.Duration, *queue.Message) error {
			active++
			require.Equal(t, 1, active)
			time.Sleep(time.Second)
			active--
			calls++
			return nil
		}}
		a := newJobAttempt(t.Context(), q, &queue.Message{VisibilityTimeout: 30 * time.Second}, time.Now(), time.Minute, 24*time.Second)
		defer a.close()
		results := make(chan error, 2)
		for range 2 {
			go func() { results <- a.extendVisibility(context.Background()) }()
		}
		require.NoError(t, <-results)
		require.NoError(t, <-results)
		require.Equal(t, 2, calls)
	})
}
