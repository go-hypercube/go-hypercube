package plugin

import "github.com/go-hypercube/go-hypercube/event"

// LifecycleEvent observes plugin registration, boot and shutdown actions.
type LifecycleEvent struct {
	// Operation identifies the invocation and its progress or outcome.
	event.Operation
	// Name identifies the plugin whose lifecycle callback was invoked.
	Name string
}
