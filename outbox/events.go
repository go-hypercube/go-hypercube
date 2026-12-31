package outbox

import (
	"context"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
)

// Notification is detached operational metadata; it never includes intent contents.
type Notification struct {
	// Operation identifies one recording invocation or relay attempt.
	event.Operation
	// Phase names a confirmed stage, or a classified failed attempt.
	Phase string
	// Scope identifies the configured application storage scope.
	Scope string
	// MessageID correlates the record with queue deliveries.
	MessageID string
	// Attempt counts database claims for the record.
	Attempt int64
	// Reason is a fixed failure classification.
	Reason string
	// RetryDelay is nonzero when retry scheduling was persisted.
	RetryDelay time.Duration
	// Namespace is the registered job namespace, when decoded.
	Namespace string
	// JobName is the registered job name, when decoded.
	JobName string
	// QueueName is the resolved destination, when decoded.
	QueueName string
}

// notify isolates optional observation callbacks from delivery correctness.
func notify(ctx context.Context, observer func(context.Context, Notification), n Notification) {
	if n.Status == event.Failed && n.Error == "" {
		n.Error = n.Reason
	}
	if observer == nil {
		return
	}
	defer func() { _ = recover() }()
	observer(ctx, n)
}

// Scope returns the configured non-secret application scope.
func (s *Store) Scope() string { return s.scope }
