package migration

import "github.com/go-hypercube/go-hypercube/event"

// Event observes execution of one migration, without including its SQL.
type Event struct {
	// Operation identifies this item's start and terminal outcome.
	event.Operation
	// Namespace identifies the owning host or plugin.
	Namespace string
	// Name identifies the registered migration.
	Name string
	// Direction is up for apply or down for revert.
	Direction string
	// BatchID identifies the outer migration invocation, if any.
	BatchID string
}

// BatchEvent observes one public migration invocation, including partial progress.
type BatchEvent struct {
	// Operation identifies the public operation and its final outcome.
	event.Operation
	// Namespace is empty when the invocation spans every namespace.
	Namespace string
	// Direction is up for apply or down for revert.
	Direction string
	// Target is the requested migration boundary, when supplied.
	Target string
	// Completed counts only item operations confirmed committed in this batch.
	Completed int
}
