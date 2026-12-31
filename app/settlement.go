package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/queue"
)

type deadLetterMetadata struct {
	// Observe keeps propagation accessible across repeated dead-letter and redrive cycles.
	Observe       *propagationCarrier `json:"_hypercube_observe,omitempty"`
	Error         string              `json:"error"`
	PreviousExtra []byte              `json:"previous_extra,omitempty"`
}

// deadLetter records the handler failure in the queue message and delegates the
// failed-state transition to the queue driver. The original Extra value is
// retained inside the failure metadata rather than discarded.
func (app *App) deadLetter(ctx context.Context, msg *queue.Message, cause error) error {
	extra, err := json.Marshal(deadLetterMetadata{
		Observe:       readJobCarrier(msg.Extra),
		Error:         app.settlementDiagnostic(msg, cause).Error(),
		PreviousExtra: msg.Extra,
	})
	if err != nil {
		return fmt.Errorf("encode dead-letter metadata for message %q: %w", msg.ID, err)
	}
	msg.Extra = extra

	if err := app.settleQueue(ctx, msg, JobSettlementDeadLetter); err != nil {
		return fmt.Errorf("dead-letter message %q: %w", msg.ID, err)
	}
	return nil
}

// reportJobSettlement uses the snapshot on success, when the driver owns msg.
func (app *App) reportJobSettlement(events deliveryEvents, msg *queue.Message, kind JobEventKind, operation JobSettlementOperation, reason string, err error) {
	at := time.Now()
	if events.production != nil {
		name := string(kind)
		if err != nil {
			name = string(JobEventSettlementFailed)
		}
		events.production.stage(name, err)
	}
	if err == nil {
		events.emit(kind, at, reason)
		return
	}

	itemErr := app.settlementDiagnostic(msg, batchItemError(err, msg))
	app.logSettlementError(operation, msg, itemErr)
	events.snapshot.Operation = operation
	events.emit(JobEventSettlementFailed, at, events.errorText(itemErr))
}

// logSettlementError logs the message-specific settlement failure, treating a
// delivery that is no longer current as a warning rather than an error.
func (app *App) logSettlementError(operation JobSettlementOperation, msg *queue.Message, itemErr error) {
	if errors.Is(itemErr, queue.ErrNotFound) {
		app.logger.Warn(
			"queue delivery is no longer current",
			"operation", operation.String(),
			"namespace", msg.Namespace,
			"job", msg.JobName,
			"message_id", msg.ID,
			"err", itemErr,
		)
		return
	}

	app.logger.Error(
		"queue settlement failed",
		"operation", operation.String(),
		"namespace", msg.Namespace,
		"job", msg.JobName,
		"message_id", msg.ID,
		"err", itemErr,
	)
}

// batchItemError extracts the item-level cause from the one-message batch calls
// used by the worker while preserving operation-level errors unchanged.
func batchItemError(err error, msg *queue.Message) error {
	var batchErr *queue.BatchError
	if !errors.As(err, &batchErr) {
		return err
	}
	for _, failure := range batchErr.Failed {
		if failure.Msg == msg {
			return failure.Err
		}
	}
	return err
}

// diagnosticError preserves the original error identity behind a fixed safe description.
type diagnosticError struct {
	// description is a framework-owned constant.
	description string
	// cause retains the original error for programmatic inspection.
	cause error
}

// Error exposes only the trusted description.
func (e *diagnosticError) Error() string { return e.description }

// ObservationMessage makes the outer description authoritative for core events.
func (e *diagnosticError) ObservationMessage() string { return e.description }

// Unwrap preserves sentinel and structured error inspection.
func (e *diagnosticError) Unwrap() error { return e.cause }

// protectedDiagnostic wraps an error without formatting external content.
func protectedDiagnostic(description string, cause error) error {
	return &diagnosticError{description: description, cause: cause}
}

// settlementDiagnostic redacts failures for encrypted or encryption-required work.
func (app *App) settlementDiagnostic(msg *queue.Message, cause error) error {
	_, required, _ := app.lookupJobPolicy(msg.Namespace, msg.JobName)
	if cause != nil && (required || msg.PayloadEncoding == queue.PayloadEncodingEncrypted) {
		return protectedDiagnostic("protected_job_settlement_failure", cause)
	}
	return cause
}

// settleQueue protects encrypted jobs from collaborator panics during settlement.
// Failures retain normal visibility recovery and are reported by reportJobSettlement.
func (app *App) settleQueue(ctx context.Context, msg *queue.Message, operation JobSettlementOperation) (err error) {
	_, required, _ := app.lookupJobPolicy(msg.Namespace, msg.JobName)
	if required || msg.PayloadEncoding == queue.PayloadEncodingEncrypted {
		defer func() {
			if value := recover(); value != nil {
				err = protectedDiagnostic("protected_job_settlement_panic", &JobPanicError{Value: value})
			}
		}()
	}
	switch operation {
	case JobSettlementAck:
		return app.queue.Ack(ctx, msg)
	case JobSettlementRetry:
		return app.queue.Retry(ctx, msg)
	case JobSettlementDeadLetter:
		return app.queue.DeadLetter(ctx, msg)
	default:
		return queue.ErrInvalidArgument
	}
}
