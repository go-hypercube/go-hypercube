package app

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/observe"
	"github.com/go-hypercube/go-hypercube/queue"
)

var (
	ErrJobPanicked              = errors.New("job handler panicked")
	ErrUnknownVisibilityTimeout = errors.New("message visibility timeout must be positive")
)

type JobPanicError struct {
	Value any
	Stack []byte
}

func (e *JobPanicError) Error() string { return fmt.Sprintf("%v: %v", ErrJobPanicked, e.Value) }
func (e *JobPanicError) Unwrap() error { return ErrJobPanicked }

// handleJob invokes the job handler and converts a panic into a JobPanicError
// containing the recovered value and stack trace.
func handleJob(ctx context.Context, j job.Job, scope *job.App, payload []byte) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = &JobPanicError{Value: value, Stack: debug.Stack()}
		}
	}()
	return j.Handle(ctx, scope, payload)
}

type attemptBudget struct {
	// handler is the time available for execution in each visibility window
	// after reserving settlement time and overhead. JobTimeout caps the
	// total runtime separately.
	handler time.Duration

	// settlement is the timeout for Ack, Retry, or DeadLetter.
	settlement time.Duration
}

// prepareLease derives handler and settlement budgets from the delivery lease,
// reserving an overhead margin without contacting the driver.
// Nonpositive or insufficient lease durations are rejected.
func (app *App) prepareLease(msg *queue.Message, op WorkerOptions) (attemptBudget, error) {
	lease := msg.VisibilityTimeout
	if lease <= 0 {
		return attemptBudget{}, ErrUnknownVisibilityTimeout
	}
	// Leave a margin for local overhead in addition to the bounded settlement.
	margin := min(time.Second, lease/10)
	settlement := min(op.SettlementTimeout, lease/4)
	handler := lease - settlement - margin
	if handler <= 0 || settlement <= 0 {
		return attemptBudget{}, fmt.Errorf("message lease too short: %w", queue.ErrInvalidArgument)
	}
	return attemptBudget{handler: handler, settlement: settlement}, nil
}

// processMessageWithOptions prepares the lease, runs the handler with a timeout,
// and acknowledges, retries, or dead-letters the delivery. Settlement uses a
// separate timeout independent of worker cancellation. Lease errors are returned;
// handler and settlement failures are handled or logged here.
func (app *App) processMessageWithOptions(ctx context.Context, msg *queue.Message, op WorkerOptions) (resultErr error) {
	ctx = extractJobContext(ctx, app.instrumentation, msg.Extra)
	ctx = observe.WithInstrumentation(ctx, app.instrumentation)
	ctx, span := observe.Start(ctx, app.instrumentation, observe.Operation{Component: "job", Name: msg.JobName, Kind: observe.KindConsumer, Namespace: msg.Namespace, Queue: msg.QueueName})
	production := &deliveryObservation{scope: span, result: observe.Result{Outcome: observe.OutcomeSuccess}}
	defer func() {
		if value := recover(); value != nil {
			span.End(observe.Result{Outcome: observe.OutcomeError, ErrorClass: "panic"})
			panic(value)
		}
		if resultErr != nil {
			production.result = observe.Result{Outcome: observe.OutcomeError, ErrorClass: observe.Classify(resultErr)}
		}
		span.End(production.result)
	}()
	ctx = event.StartActivity(ctx)
	started := time.Now()
	events := newDeliveryEvents(app.jobPublisher(ctx, msg.Namespace), msg, op.workerID, started)
	events.production = production
	production.stage("popped", nil)
	events.snapshot.ID = event.ActivityFrom(ctx).ID
	events.emit(JobEventPopped, started, "")
	budget, err := app.prepareLease(msg, op)
	if err != nil {
		production.stage("preparation_failed", err)
		return err
	}
	settle := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), budget.settlement)
	}

	j, required, ok := app.lookupJobPolicy(msg.Namespace, msg.JobName)
	if !ok {
		cause := fmt.Errorf("job %q not registered in namespace %q", msg.JobName, msg.Namespace)
		production.stage("unregistered", cause)
		app.logger.Error(
			"unregistered job, dead-lettering",
			"namespace", msg.Namespace,
			"job", msg.JobName,
		)
		settleCtx, settleCancel := settle()
		defer settleCancel()
		app.reportJobSettlement(events, msg, JobEventDeadLettered, JobSettlementDeadLetter, events.errorText(cause), app.deadLetter(settleCtx, msg, cause))
		return nil
	}

	attempt := newJobAttempt(ctx, app.queue, msg, started, op.JobTimeout, budget.handler)
	defer attempt.close()
	prepared, prepErr := app.preparePayload(attempt.ctx, msg, required)
	sensitive := required || msg.PayloadEncoding == queue.PayloadEncodingEncrypted
	if prepErr != nil {
		attempt.close()
		production.stage("payload_rejected", prepErr)
		events.emit(JobEventPayloadRejected, time.Now(), events.errorText(prepErr))
		settleCtx, cancel := settle()
		defer cancel()
		policy := job.RetryPolicyFor(j)
		unknown := errors.Is(prepErr, payload.ErrUnknownKey)
		canceled := errors.Is(prepErr, context.Canceled) || errors.Is(prepErr, context.DeadlineExceeded)
		limit := policy.MaxAttempts()
		if unknown {
			limit = min(5, max(1, limit))
		}
		if (unknown || canceled) && msg.Attempt < limit {
			msg.Delay = policy.Backoff(msg.Attempt)
			if unknown {
				msg.Delay = min(5*time.Minute, max(time.Second, msg.Delay))
			}
			app.reportJobSettlement(events, msg, JobEventRetried, JobSettlementRetry, events.errorText(prepErr), app.settleQueue(settleCtx, msg, JobSettlementRetry))
		} else {
			app.reportJobSettlement(events, msg, JobEventDeadLettered, JobSettlementDeadLetter, events.errorText(prepErr), app.deadLetter(settleCtx, msg, prepErr))
		}
		return nil
	}
	production.stage("prepared", nil)
	scope := app.forJob(j, msg, attempt.extendVisibility)
	production.stage("handler_started", nil)
	events.emit(JobEventHandlerStarted, time.Now(), "")
	handlerStarted := time.Now()
	runErr := handleJob(attempt.ctx, j, scope, prepared)
	production.stage("handler_finished", runErr, time.Since(handlerStarted))
	finished := time.Now()
	attempt.close()
	permanent := job.IsPermanent(runErr)
	if sensitive && runErr != nil {
		switch {
		case errors.Is(runErr, ErrJobPanicked):
			runErr = protectedDiagnostic("protected_job_panic", runErr)
		case errors.Is(runErr, context.Canceled), errors.Is(runErr, context.DeadlineExceeded):
			runErr = protectedDiagnostic("protected_job_canceled", runErr)
		case permanent:
			runErr = protectedDiagnostic("protected_job_permanent_failure", runErr)
		default:
			runErr = protectedDiagnostic("protected_job_handler_failure", runErr)
		}
	}
	failure := events.errorText(runErr)
	var panicErr *JobPanicError
	if !sensitive && errors.As(runErr, &panicErr) {
		events.snapshot.Stack = string(panicErr.Stack)
	}
	events.emit(JobEventHandlerFinished, finished, failure)
	if !sensitive && errors.As(runErr, &panicErr) {
		app.logger.Error("job panicked", "namespace", msg.Namespace, "job", msg.JobName, "err", panicErr, "stack", string(panicErr.Stack))
	}

	// A successful handler still gets acknowledged if shutdown races with its
	// return. Cancellation alone must not turn completed work into a retry.
	ctx, settleCancel := settle()
	defer settleCancel()
	if runErr == nil {
		app.reportJobSettlement(events, msg, JobEventAcked, JobSettlementAck, "", app.settleQueue(ctx, msg, JobSettlementAck))
		return nil
	}

	policy := job.RetryPolicyFor(j)
	if permanent || msg.Attempt >= policy.MaxAttempts() {
		reason := "job exhausted retries, dead-lettering"
		if permanent {
			reason = "job marked failure as permanent, dead-lettering"
		}
		app.logger.Error(
			reason,
			"namespace", msg.Namespace,
			"job", msg.JobName,
			"attempt", msg.Attempt,
			"err", runErr,
		)
		app.reportJobSettlement(events, msg, JobEventDeadLettered, JobSettlementDeadLetter, failure, app.deadLetter(ctx, msg, runErr))
		return nil
	}

	msg.Delay = policy.Backoff(msg.Attempt)
	app.reportJobSettlement(events, msg, JobEventRetried, JobSettlementRetry, failure, app.settleQueue(ctx, msg, JobSettlementRetry))
	return nil
}
