package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/go-hypercube/go-hypercube/observe"
	"github.com/go-hypercube/go-hypercube/queue"
)

const (
	defaultWorkerConcurrency  = 1
	defaultWorkerErrorBackoff = 200 * time.Millisecond
)

// Worker starts op.Concurrency consumers for op.QueueName and blocks until ctx
// ends and every consumer exits. Queue.Pop owns waiting and long-poll behavior;
// the app does not add a second polling loop around an empty queue.
func (app *App) Worker(ctx context.Context, op WorkerOptions) (err error) {
	if err := app.executionError(); err != nil {
		return err
	}
	if app.queue == nil {
		return queue.ErrQueueRequired
	}
	if err := op.validate(); err != nil {
		return err
	}
	op.applyDefaults(app)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	action := observation.BeginInstrumented(ctx, app.Events(), app.instrumentation, observe.Operation{Component: "worker", Name: "worker", Kind: observe.KindInternal, Queue: op.QueueName}, "worker", func(meta event.Operation) any {
		op.workerID = meta.ID
		return WorkerEvent{Operation: meta, QueueName: op.QueueName}
	})
	ctx = action.Context(ctx)
	defer action.End(ctx, &err)
	originalHandler := op.ErrorHandler
	op.ErrorHandler = func(cause error) {
		_ = app.Events().Publish(ctx, WorkerErrorEvent{WorkerID: op.workerID, QueueName: op.QueueName, Error: observation.ErrorText(cause)})
		originalHandler(cause)
	}

	errs := make([]error, op.Concurrency)
	var wg sync.WaitGroup
	for i := range op.Concurrency {
		wg.Go(func() {
			if err := app.consumeQueue(ctx, op); err != nil {
				errs[i] = err
				cancel()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// consumeQueue processes deliveries until ctx is canceled or a fatal lease
// contract error occurs. It reports infrastructure errors through ErrorHandler
// and waits for ErrorBackoff before retrying recoverable failures.
func (app *App) consumeQueue(ctx context.Context, op WorkerOptions) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		msgs, err := app.queue.Pop(ctx, op.QueueName, 1)
		if err != nil {
			if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
				return nil
			}
			if errors.Is(err, queue.ErrEmpty) {
				continue
			}

			op.ErrorHandler(fmt.Errorf("pop queue %q: %w", op.QueueName, err))
			if !waitForQueueRetry(ctx, op.ErrorBackoff) {
				return nil
			}
			continue
		}

		for _, msg := range msgs {
			if msg == nil {
				op.ErrorHandler(fmt.Errorf(
					"pop queue %q returned a nil message: %w",
					op.QueueName,
					queue.ErrInvalidArgument,
				))
				continue
			}

			// Handlers observe worker cancellation. Settlement has a separate,
			// bounded context so cancellation does not abandon the delivery.
			if err := app.processMessageWithOptions(ctx, msg, op); err != nil {
				if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
					return nil
				}
				op.ErrorHandler(err)
				if errors.Is(err, ErrUnknownVisibilityTimeout) || errors.Is(err, queue.ErrInvalidArgument) {
					return err
				}
				if !waitForQueueRetry(ctx, op.ErrorBackoff) {
					return nil
				}
			}
		}
	}
}

// waitForQueueRetry waits for delay and reports whether it elapsed before ctx
// was canceled.
func waitForQueueRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// WorkerOptions configures a call to Worker.
type WorkerOptions struct {
	// JobTimeout caps total handler execution, including after explicit visibility
	// renewals; defaults to one minute. Handlers must
	// honor their context. Go cannot forcibly stop a handler that ignores it.
	JobTimeout time.Duration
	// SettlementTimeout bounds Ack, Retry or DeadLetter after a handler exits.
	// Defaults to five seconds, independently of worker cancellation.
	SettlementTimeout time.Duration

	// QueueName is the queue to consume from. Required.
	QueueName string

	// Concurrency is the maximum number of jobs processed concurrently. Each
	// consumer owns at most one in-flight delivery at a time. Defaults to 1.
	Concurrency int

	// ErrorBackoff is the delay before retrying Pop after an infrastructure
	// error. ErrEmpty does not use this delay because Pop already waited for the
	// driver-configured polling timeout. Defaults to 200ms.
	ErrorBackoff time.Duration

	// ErrorHandler receives Pop and lease infrastructure and contract errors. It is called
	// by consumer goroutines and therefore must be safe for concurrent use.
	// ErrEmpty and context cancellation are not reported. A nil handler defaults
	// to structured logging through app.Logger().
	ErrorHandler func(err error)

	// workerID connects deliveries and infrastructure errors to this invocation.
	workerID string
}

// applyDefaults fills unset timeouts, nonpositive concurrency and backoff, and
// a nil error handler with worker defaults using the app logger.
func (o *WorkerOptions) applyDefaults(app *App) {
	if o.JobTimeout == 0 {
		o.JobTimeout = time.Minute
	}
	if o.SettlementTimeout == 0 {
		o.SettlementTimeout = 5 * time.Second
	}
	if o.Concurrency <= 0 {
		o.Concurrency = defaultWorkerConcurrency
	}
	if o.ErrorBackoff <= 0 {
		o.ErrorBackoff = defaultWorkerErrorBackoff
	}
	if o.ErrorHandler == nil {
		o.ErrorHandler = func(err error) {
			app.logger.Error("queue pop failed", "queue", o.QueueName, "err", err)
		}
	}
}

// validate rejects negative timeouts and an empty queue name.
func (o WorkerOptions) validate() error {
	if o.JobTimeout < 0 || o.SettlementTimeout < 0 {
		return errors.New("worker timeouts must not be negative")
	}
	if o.QueueName == "" {
		return errors.New("queue name is required")
	}
	return nil
}
