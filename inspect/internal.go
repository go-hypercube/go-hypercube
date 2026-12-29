package inspect

import (
	"context"

	"github.com/go-hypercube/go-hypercube/event"
)

// eventSuppressed marks infrastructure calls so instrumented dependencies cannot recurse.
func eventSuppressed(ctx context.Context) context.Context { return event.Suppress(ctx) }

// errorDescription isolates application error formatting from business outcomes.
func errorDescription(err error) (text string) {
	if err == nil {
		return ""
	}
	defer func() {
		if recover() != nil {
			text = "error description unavailable"
		}
	}()
	return err.Error()
}
