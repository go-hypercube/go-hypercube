package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/queue"
)

// jobAttempt owns cancellation and renewal for one delivery. The gate gives
// driver operations exclusive access to msg; mu protects only local state, so
// slow backend I/O cannot delay lease cancellation.
type jobAttempt struct {
	// ctx is passed to the handler and inherits the fixed overall deadline.
	ctx context.Context
	// cancel ends the handler context with a cause.
	cancel context.CancelCauseFunc
	// hardCancel releases the context that owns the fixed overall deadline.
	hardCancel context.CancelFunc

	// extender renews the delivery in the backend, if the driver supports it.
	extender queue.VisibilityExtender
	// msg is the current delivery passed to the driver for renewal.
	msg *queue.Message
	// lease is the original message visibility duration used for each renewal.
	lease time.Duration
	// execution is the lease duration minus the settlement budget and overhead.
	execution time.Duration

	// gate serializes renewals and lets close wait for an active renewal.
	gate chan struct{}
	// mu protects cutoff and closed.
	mu sync.Mutex
	// cutoff is when the current visibility window requires execution to stop.
	cutoff time.Time
	// closed prevents further renewal once attempt cleanup begins.
	closed bool
	// changed wakes the watcher to reread cutoff after renewal.
	changed chan struct{}
	// done closes when the watcher exits.
	done chan struct{}
	// closeOnce makes cleanup safe to call more than once.
	closeOnce sync.Once
}

// newJobAttempt sets the overall deadline and the initial visibility cutoff
// relative to started, then starts the cutoff watcher. The caller must close
// the attempt before settling the delivery.
func newJobAttempt(parent context.Context, q queue.Queue, msg *queue.Message, started time.Time, timeout, execution time.Duration) *jobAttempt {
	hardCtx, hardCancel := context.WithDeadline(parent, started.Add(timeout))
	ctx, cancel := context.WithCancelCause(hardCtx)
	extender, _ := q.(queue.VisibilityExtender)
	a := &jobAttempt{
		ctx: ctx, cancel: cancel, hardCancel: hardCancel, extender: extender,
		msg: msg, lease: msg.VisibilityTimeout, execution: execution,
		gate: make(chan struct{}, 1), cutoff: started.Add(execution),
		changed: make(chan struct{}, 1), done: make(chan struct{}),
	}
	go a.watchLease()
	return a
}

// watchLease waits for the current cutoff, rereading it when renewal signals a
// change. It cancels execution at the cutoff and exits when the attempt ends.
func (a *jobAttempt) watchLease() {
	defer close(a.done)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		a.mu.Lock()
		remaining := time.Until(a.cutoff)
		if remaining <= 0 {
			a.cancel(context.DeadlineExceeded)
			a.mu.Unlock()
			return
		}
		a.mu.Unlock()
		timer.Reset(remaining)
		select {
		case <-a.ctx.Done():
			return
		case <-a.changed:
		case <-timer.C:
		}
	}
}

// activeLocked also checks time synchronously: a delayed timer goroutine must
// never allow a late renewal to revive an expired attempt.
func (a *jobAttempt) activeLocked() error {
	if a.closed {
		return queue.ErrNotFound
	}
	if err := a.ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	deadline, hasDeadline := a.ctx.Deadline()
	if !now.Before(a.cutoff) || (hasDeadline && !now.Before(deadline)) {
		a.cancel(context.DeadlineExceeded)
		return context.DeadlineExceeded
	}
	return nil
}

// extendVisibility asks the driver to reset visibility for the current delivery.
// After success, it moves the local cutoff if the attempt and caller are still
// active. The overall deadline stays fixed.
func (a *jobAttempt) extendVisibility(ctx context.Context) error {
	// Combine caller cancellation with attempt cancellation, even when the job
	// passes Background. Stop the callback before this operation returns.
	opCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(a.ctx, cancel)
	defer stop()
	defer cancel()
	select {
	case a.gate <- struct{}{}:
		defer func() { <-a.gate }()
	case <-opCtx.Done():
		// Retained scopes consistently report a closed delivery.
		a.mu.Lock()
		closed := a.closed
		a.mu.Unlock()
		if closed {
			return queue.ErrNotFound
		}
		return opCtx.Err()
	}
	a.mu.Lock()
	err := a.activeLocked()
	a.mu.Unlock()
	if err != nil {
		return err
	}
	if err := opCtx.Err(); err != nil {
		return err
	}
	if a.extender == nil {
		return job.ErrVisibilityExtensionUnavailable
	}
	started := time.Now()
	err = a.extender.ExtendVisibility(opCtx, a.lease, a.msg)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		if errors.Is(err, queue.ErrNotFound) {
			a.cancel(err)
		}
		return fmt.Errorf("renew message %q lease: %w", a.msg.ID, err)
	}
	if err := a.activeLocked(); err != nil {
		return err
	}
	if err := opCtx.Err(); err != nil {
		return err
	}
	a.cutoff = started.Add(a.execution)
	select {
	case a.changed <- struct{}{}:
	default:
	}
	return nil
}

// close prevents further renewal, cancels the attempt, and waits for the active
// renewal and cutoff watcher to finish before the caller settles the delivery.
func (a *jobAttempt) close() {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		a.closed = true
		a.cancel(context.Canceled)
		a.hardCancel()
		a.mu.Unlock()
		// Cancellation stops in-flight renewal; acquiring the gate drains it
		// before the worker can transfer delivery ownership during settlement.
		a.gate <- struct{}{}
		<-a.gate
		<-a.done
	})
}
