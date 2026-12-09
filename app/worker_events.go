package app

import "github.com/go-hypercube/go-hypercube/event"

// WorkerEvent observes one Worker invocation rather than individual consumers.
type WorkerEvent struct {
	// Operation identifies the worker's start and terminal outcome.
	event.Operation
	// QueueName identifies the consumed queue.
	QueueName string
}

// WorkerErrorEvent observes an infrastructure error passed to WorkerOptions.ErrorHandler.
type WorkerErrorEvent struct {
	// WorkerID identifies the Worker invocation reporting this error.
	WorkerID string
	// QueueName identifies the affected queue.
	QueueName string
	// Error is the detached infrastructure failure description.
	Error string
}
