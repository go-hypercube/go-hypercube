package job

import "github.com/go-hypercube/go-hypercube/event"

// DispatchEvent observes enqueue admission without exposing the job payload.
type DispatchEvent struct {
	// Operation identifies the dispatch invocation and its outcome.
	event.Operation
	// Namespace identifies the registered job's owner.
	Namespace string
	// JobName identifies the registered job.
	JobName string
	// QueueName is the resolved queue, empty until job lookup succeeds.
	QueueName string
	// MessageID identifies the enqueue request and resulting logical message.
	MessageID string
}
