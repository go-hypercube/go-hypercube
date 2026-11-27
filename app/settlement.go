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
	Error         string `json:"error"`
	PreviousExtra []byte `json:"previous_extra,omitempty"`
}

// deadLetter records the handler failure in the queue message and delegates the
// failed-state transition to the queue driver. The original Extra value is
// retained inside the failure metadata rather than discarded.
func (app *App) deadLetter(ctx context.Context, msg *queue.Message, cause error) error {
	extra, err := json.Marshal(deadLetterMetadata{
		Error:         cause.Error(),
		PreviousExtra: msg.Extra,
	})
	if err != nil {
		return fmt.Errorf("encode dead-letter metadata for message %q: %w", msg.ID, err)
	}
	msg.Extra = extra

	if err := app.queue.DeadLetter(ctx, msg); err != nil {
		return fmt.Errorf("dead-letter message %q: %w", msg.ID, err)
	}
	return nil
}

// reportJobSettlement uses the snapshot on success, when the driver owns msg.
func (app *App) reportJobSettlement(events deliveryEvents, msg *queue.Message, kind JobEventKind, operation JobSettlementOperation, reason string, err error) {
	at := time.Now()
	if err == nil {
		events.emit(kind, at, reason)
		return
	}

	itemErr := batchItemError(err, msg)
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
