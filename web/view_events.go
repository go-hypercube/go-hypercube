package web

import "github.com/go-hypercube/go-hypercube/event"

// ViewEvent observes template rendering without retaining template data or HTML.
type ViewEvent struct {
	// Operation identifies rendering and its terminal outcome.
	event.Operation
	// Name identifies the configured template.
	Name string
}
