package cmd

import "github.com/go-hypercube/go-hypercube/event"

// Event observes a command invocation without exposing arguments or results.
type Event struct {
	// Operation identifies the invocation and its terminal outcome.
	event.Operation
	// Namespace identifies the owning host or plugin.
	Namespace string
	// Name identifies the registered command.
	Name string
}
