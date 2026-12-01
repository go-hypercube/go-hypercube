package app

import (
	"sync/atomic"
	"time"

	"github.com/go-hypercube/go-hypercube/queue"
)

// JobEventKind identifies a point in the lifecycle of a queue delivery.
type JobEventKind string

const (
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
	Kind      JobEventKind
	Time      time.Time
	MessageID string
	QueueName string
	Namespace string
	JobName   string
	Attempt   int
	// Error describes a failed handler, the reason for a retry or dead-letter,
	// or a settlement error, depending on Kind.
	Error string
	// Operation identifies the failed operation for JobEventSettlementFailed.
	// Other events use JobSettlementNone.
	Operation JobSettlementOperation
}

const jobEventBufferSize = 256

// startJobObserver returns a nonblocking publisher and a drain function.
// The worker must stop all publishers before draining.
func (app *App) startJobObserver(queueName string, observe func(JobEvent)) (publish func(JobEvent), drain func()) {
	events := make(chan JobEvent, jobEventBufferSize)
	done := make(chan struct{})
	var dropped atomic.Uint64
	go func() {
		defer close(done)
		for event := range events {
			app.deliverJobEvent(observe, event)
		}
	}()

	return func(event JobEvent) {
			select {
			case events <- event:
			default:
				dropped.Add(1)
			}
		}, func() {
			close(events)
			<-done
			if count := dropped.Load(); count > 0 {
				app.logger.Warn("job observer events dropped", "queue", queueName, "count", count)
			}
		}
}

func (app *App) deliverJobEvent(observe func(JobEvent), event JobEvent) {
	defer func() {
		if value := recover(); value != nil {
			app.logger.Error("job observer panicked", "kind", event.Kind, "message_id", event.MessageID, "panic", value)
		}
	}()
	observe(event)
}

// deliveryEvents keeps a copy of the delivery metadata for use after the
// worker transfers ownership of the message during settlement.
type deliveryEvents struct {
	publish  func(JobEvent)
	snapshot JobEvent
}

func newDeliveryEvents(publish func(JobEvent), msg *queue.Message) deliveryEvents {
	if publish == nil {
		return deliveryEvents{}
	}
	return deliveryEvents{
		publish: publish,
		snapshot: JobEvent{
			MessageID: msg.ID,
			QueueName: msg.QueueName,
			Namespace: msg.Namespace,
			JobName:   msg.JobName,
			Attempt:   msg.Attempt,
		},
	}
}

func (events deliveryEvents) errorText(err error) string {
	if events.publish == nil || err == nil {
		return ""
	}
	return err.Error()
}

func (events deliveryEvents) emit(kind JobEventKind, at time.Time, errText string) {
	if events.publish == nil {
		return
	}
	event := events.snapshot
	event.Kind = kind
	event.Time = at
	event.Error = errText
	events.publish(event)
}
