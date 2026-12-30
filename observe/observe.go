// Package observe supplies dependency-free, value-only production instrumentation.
// Observers must return promptly and own any asynchronous work and shutdown.
package observe

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
)

const (
	// KindInternal identifies an in-process operation.
	KindInternal = "internal"
	// KindServer identifies an incoming request.
	KindServer = "server"
	// KindClient identifies an outgoing dependency operation.
	KindClient = "client"
	// KindProducer identifies queue submission.
	KindProducer = "producer"
	// KindConsumer identifies one delivery attempt.
	KindConsumer = "consumer"
	// OutcomeSuccess identifies confirmed successful work.
	OutcomeSuccess = "success"
	// OutcomeError identifies failed work.
	OutcomeError = "error"
	// OutcomeSkipped identifies intentionally omitted work.
	OutcomeSkipped = "skipped"
)

// Operation contains selected scalar metadata copied at the start of an operation.
// Names and routes should be registration names/templates, never raw input or secrets.
type Operation struct {
	// Component identifies the framework subsystem.
	Component string
	// Name identifies the registered operation or lifecycle action.
	Name string
	// Kind selects internal, server, producer, or consumer semantics.
	Kind string
	// Namespace identifies the registered plugin or host namespace.
	Namespace string
	// Queue identifies the configured queue.
	Queue string
	// Method is the incoming HTTP method.
	Method string
	// Route is the registered HTTP route template when already known.
	Route string
}

// Stage records a confirmed point within an operation without application data.
type Stage struct {
	// Duration measures a completed sub-operation when supplied, otherwise zero.
	Duration time.Duration
	// Name identifies the framework-defined stage.
	Name string
	// Outcome describes success, error, or skipped work.
	Outcome string
	// ErrorClass is a fixed classification, never an error message.
	ErrorClass string
}

// Result contains selected terminal metadata, copied after application work ends.
type Result struct {
	// Queue is the final configured queue when resolved after operation start.
	Queue string
	// Outcome describes success, error, or skipped work.
	Outcome string
	// ErrorClass is a fixed classification, never an error message.
	ErrorClass string
	// Route is the final registered HTTP route template.
	Route string
	// Status is the final HTTP status, or zero for other operations.
	Status int
}

// Instrumentation creates scopes and propagates distributed execution context.
// Implementations must be safe for concurrent calls and avoid retaining carriers.
type Instrumentation interface {
	// Start starts an operation and returns its context for nested work.
	// The returned context must derive from its input with unchanged cancellation and deadline.
	Start(context.Context, Operation) (context.Context, Scope)
	// Inject writes propagation fields into a caller-owned carrier.
	Inject(context.Context, map[string]string)
	// Extract reads propagation fields and returns a context for incoming work.
	// The returned context must derive from its input with unchanged cancellation and deadline.
	Extract(context.Context, map[string]string) context.Context
}

// Scope observes an operation's stages and terminal outcome.
type Scope interface {
	// Event observes a value-only stage while the scope is active.
	Event(Stage)
	// End finishes the operation exactly once when used through Start.
	End(Result)
}

// instrumentationKey separates the observer from application context values.
type instrumentationKey struct{}

// instrumentationValue permits clearing an observer without a nil context value.
type instrumentationValue struct {
	// instrumentation is the optional context observer.
	instrumentation Instrumentation
}

// WithInstrumentation associates a caller-owned observer with a context.
func WithInstrumentation(ctx context.Context, i Instrumentation) context.Context {
	return context.WithValue(ctx, instrumentationKey{}, instrumentationValue{i})
}

// FromContext returns the associated observer, or nil when instrumentation is absent.
func FromContext(ctx context.Context) Instrumentation {
	value, _ := ctx.Value(instrumentationKey{}).(instrumentationValue)
	return value.instrumentation
}

// Classify maps an error to a bounded label without formatting it.
func Classify(err error) (classification string) {
	classification = "error"
	defer func() { _ = recover() }()
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "error"
	}
}

// ancestryToken gives each observer invocation an independently comparable identity.
type ancestryToken byte

// accept returns only descendants that preserve application cancellation and deadlines.
func accept(original, returned context.Context, token *ancestryToken) context.Context {
	if returned == nil || returned.Value(token) != token || returned.Done() != original.Done() {
		return original
	}
	deadline, hasDeadline := original.Deadline()
	got, hasGot := returned.Deadline()
	if hasDeadline != hasGot || (hasDeadline && !deadline.Equal(got)) {
		return original
	}
	return returned
}

// Start isolates observer panics and preserves caller values and cancellation.
// Returned contexts must derive from the supplied context without changing its cancellation.
// A nil observer or suppressed context yields an inert scope and unchanged context.
func Start(ctx context.Context, i Instrumentation, op Operation) (out context.Context, scope Scope) {
	out, scope = ctx, &safeScope{}
	if i == nil || event.Suppressed(ctx) {
		return
	}
	defer func() { _ = recover() }()
	token := new(ancestryToken)
	supplied := context.WithValue(ctx, token, token)
	values, inner := i.Start(supplied, op)
	out, scope = accept(ctx, values, token), &safeScope{inner: inner}
	return
}

// Inject isolates observer panics and commits propagation fields only on success.
func Inject(ctx context.Context, i Instrumentation, carrier map[string]string) {
	if i == nil || carrier == nil || event.Suppressed(ctx) {
		return
	}
	defer func() { _ = recover() }()
	copy := maps.Clone(carrier)
	i.Inject(ctx, copy)
	maps.Copy(carrier, copy)
}

// Extract isolates observer panics and preserves application values and cancellation.
func Extract(ctx context.Context, i Instrumentation, carrier map[string]string) (out context.Context) {
	out = ctx
	if i == nil || len(carrier) == 0 || event.Suppressed(ctx) {
		return
	}
	defer func() { _ = recover() }()
	token := new(ancestryToken)
	supplied := context.WithValue(ctx, token, token)
	out = accept(ctx, i.Extract(supplied, maps.Clone(carrier)), token)
	return
}

// safeScope serializes callbacks, ignores observer panics and prevents repeated End.
type safeScope struct {
	// mu serializes callbacks and terminal state.
	mu sync.Mutex
	// inner is the caller-owned observer scope, possibly nil.
	inner Scope
	// ended rejects callbacks after completion.
	ended bool
}

// Event delivers a stage without allowing an observer to interrupt application work.
func (s *safeScope) Event(stage Stage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || s.inner == nil {
		return
	}
	defer func() { _ = recover() }()
	s.inner.Event(stage)
}

// End delivers the terminal result at most once, isolating observer panics.
func (s *safeScope) End(result Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ended = true
	if s.inner == nil {
		return
	}
	defer func() { _ = recover() }()
	s.inner.End(result)
}
