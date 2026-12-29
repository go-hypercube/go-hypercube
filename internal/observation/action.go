// Package observation instruments framework operations without affecting their results.
package observation

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
)

// Action tracks one operation's start and terminal notification.
type Action struct {
	// client publishes immutable notifications in the operation's namespace.
	client *event.Client
	// wrap supplies the subsystem-specific snapshot for each status.
	wrap func(event.Operation) any
	// operation identifies the observed action.
	operation event.Operation
	// activity ties the operation identity to its nested execution context.
	activity event.Activity
	// started supplies a monotonic duration origin.
	started time.Time
}

// Begin publishes the start of an operation without changing its execution result.
func Begin(ctx context.Context, client *event.Client, name string, wrap func(event.Operation) any) *Action {
	a := &Action{client: client, wrap: wrap, operation: event.Operation{ID: rand.Text(), Action: name, Status: event.Started}, started: time.Now()}
	parent := event.ActivityFrom(ctx)
	a.activity = event.Activity{ID: a.operation.ID, ParentID: parent.ID, RootID: parent.RootID}
	if a.activity.RootID == "" {
		a.activity.RootID = a.operation.ID
	}
	a.publish(ctx)
	return a
}

// Skip marks an operation that intentionally performed no work.
func (a *Action) Skip() { a.operation.Status = event.Skipped }

// Finish publishes a terminal snapshot after all operation bookkeeping.
func (a *Action) Finish(ctx context.Context, err error) {
	if a.client != nil {
		_ = a.client.Publish(a.Context(ctx), a.Result(err))
	}
}

// Result constructs a terminal snapshot without publishing it, allowing an owner
// to include notification-drain failures before closing its bus with a final event.
func (a *Action) Result(err error) any {
	if a.operation.Status != event.Skipped {
		a.operation.Status = event.Completed
	}
	if err != nil {
		a.operation.Status, a.operation.Error = event.Failed, ErrorText(err)
	}
	a.operation.Duration = time.Since(a.started)
	return a.wrap(a.operation)
}

// observationMessage supplies a detached failure description without private data.
type observationMessage interface {
	// ObservationMessage returns text safe for framework notification payloads.
	ObservationMessage() string
}

// ErrorText preserves ordinary error descriptions and respects errors with private
// execution details, including when another operation wraps or joins those errors.
func ErrorText(err error) string {
	if err == nil {
		return ""
	}
	var safe observationMessage
	if errors.As(err, &safe) {
		return safe.ObservationMessage()
	}
	return err.Error()
}

// End is deferred with the named result to observe failure without swallowing panics.
func (a *Action) End(ctx context.Context, result *error) {
	if a == nil {
		return
	}
	if value := recover(); value != nil {
		a.operation.Stack = string(debug.Stack())
		a.Finish(ctx, fmt.Errorf("operation panicked: %v", value))
		panic(value)
	}
	a.Finish(ctx, *result)
}

// publish deliberately ignores admission errors: observation cannot fail an action.
func (a *Action) publish(ctx context.Context) {
	if a.client != nil {
		_ = a.client.Publish(a.Context(ctx), a.wrap(a.operation))
	}
}

// Context associates nested work with this invocation without changing cancellation.
func (a *Action) Context(ctx context.Context) context.Context {
	return event.WithActivity(ctx, a.activity)
}
