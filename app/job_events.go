package app

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/go-hypercube/go-hypercube/queue"
)

// JobEventKind identifies a point in the lifecycle of a queue delivery.
type JobEventKind string

const (
	// JobEventPayloadRejected records preparation failure before settlement.
	JobEventPayloadRejected JobEventKind = "payload_rejected"
	// JobEventPopped records a delivery received from the queue.
	JobEventPopped JobEventKind = "popped"
	// JobEventHandlerStarted records that the worker is about to invoke the handler.
	JobEventHandlerStarted JobEventKind = "handler_started"
	// JobEventHandlerFinished records the handler's outcome before settlement.
	JobEventHandlerFinished JobEventKind = "handler_finished"
	// JobEventAcked records a successful acknowledgment.
	JobEventAcked JobEventKind = "acked"
	// JobEventRetried records a successful requeue for another attempt.
	JobEventRetried JobEventKind = "retried"
	// JobEventDeadLettered records a successful move to the dead-letter queue.
	JobEventDeadLettered JobEventKind = "dead_lettered"
	// JobEventSettlementFailed records an error from a settlement operation.
	JobEventSettlementFailed JobEventKind = "settlement_failed"
)

// JobSettlementOperation identifies the attempted settlement of a delivery.
type JobSettlementOperation uint8

const (
	// JobSettlementNone applies to events outside settlement failure.
	JobSettlementNone JobSettlementOperation = iota
	JobSettlementAck
	JobSettlementRetry
	JobSettlementDeadLetter
)

// String returns the operation label used in logs.
func (op JobSettlementOperation) String() string {
	switch op {
	case JobSettlementNone:
		return "none"
	case JobSettlementAck:
		return "ack"
	case JobSettlementRetry:
		return "retry"
	case JobSettlementDeadLetter:
		return "dead-letter"
	default:
		return "unknown"
	}
}

// JobEvent is a snapshot of a delivery that an observer can safely retain.
type JobEvent struct {
	// ID identifies one delivery attempt across all its notifications.
	ID string
	// WorkerID identifies the Worker invocation that owns this attempt.
	WorkerID string
	// Duration is elapsed time since the delivery was popped.
	Duration time.Duration
	// Kind identifies the delivery or settlement stage.
	Kind JobEventKind
	// Time records when this stage occurred.
	Time time.Time
	// MessageID identifies the logical queued message.
	MessageID string
	// QueueName identifies its queue.
	QueueName string
	// Namespace retains the original routing namespace, even if malformed.
	Namespace string
	// JobName identifies the requested handler.
	JobName string
	// Attempt is the driver's delivery-attempt number.
	Attempt int
	// Stack contains available handler panic stack information; protected jobs omit it.
	Stack string
	// Error describes a failed handler, the reason for a retry or dead-letter,
	// or a settlement error, depending on Kind.
	Error string
	// Operation identifies the failed operation for JobEventSettlementFailed.
	// Other events use JobSettlementNone.
	Operation JobSettlementOperation
}

// deliveryEvents keeps a copy of the delivery metadata for use after the
// worker transfers ownership of the message during settlement.
type deliveryEvents struct {
	// production owns the live delivery scope independently of inspection.
	production *deliveryObservation
	// publish admits detached snapshots to the shared bus.
	publish func(JobEvent)
	// started supplies the delivery attempt duration origin.
	started time.Time
	// snapshot retains only owned scalar delivery metadata.
	snapshot JobEvent
}

// newDeliveryEvents copies identity before settlement transfers message ownership.
func newDeliveryEvents(publish func(JobEvent), msg *queue.Message, workerID string, started time.Time) deliveryEvents {
	if publish == nil {
		return deliveryEvents{}
	}
	return deliveryEvents{
		publish: publish,
		started: started,
		snapshot: JobEvent{
			ID: rand.Text(), WorkerID: workerID,
			MessageID: msg.ID,
			QueueName: msg.QueueName,
			Namespace: msg.Namespace,
			JobName:   msg.JobName,
			Attempt:   msg.Attempt,
		},
	}
}

// errorText captures a detached error description.
func (events deliveryEvents) errorText(err error) string {
	if events.publish == nil || err == nil {
		return ""
	}
	return observation.ErrorText(err)
}

// emit publishes a copied delivery snapshot with the current stage.
func (events deliveryEvents) emit(kind JobEventKind, at time.Time, errText string) {
	if events.publish == nil {
		return
	}
	event := events.snapshot
	event.Kind = kind
	event.Time = at
	event.Error = errText
	event.Duration = max(0, at.Sub(events.started))
	events.publish(event)
}

// jobPublisher binds delivery observations to their original namespace and context.
func (app *App) jobPublisher(ctx context.Context, namespace string) func(JobEvent) {
	client := app.eventClient(namespace)
	return func(e JobEvent) { _ = client.Publish(ctx, e) }
}
