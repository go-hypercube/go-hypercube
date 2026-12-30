package observe

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
)

// testObserver scripts callbacks to exercise instrumentation isolation.
type testObserver struct {
	// start implements the configured Start callback.
	start func(context.Context, Operation) (context.Context, Scope)
	// inject implements the configured Inject callback.
	inject func(context.Context, map[string]string)
	// extract implements the configured Extract callback.
	extract func(context.Context, map[string]string) context.Context
}

// Start delegates to the scripted callback.
func (o testObserver) Start(ctx context.Context, op Operation) (context.Context, Scope) {
	return o.start(ctx, op)
}

// Inject delegates to the scripted callback.
func (o testObserver) Inject(ctx context.Context, carrier map[string]string) { o.inject(ctx, carrier) }

// Extract delegates to the scripted callback.
func (o testObserver) Extract(ctx context.Context, carrier map[string]string) context.Context {
	return o.extract(ctx, carrier)
}

// testScope counts callback delivery and can deliberately panic.
type testScope struct {
	// events counts delivered stages under the safe scope's mutex.
	events int
	// ends counts terminal callbacks under the safe scope's mutex.
	ends int
	// panics enables panics in both callbacks.
	panics bool
}

// Event records a stage, optionally panicking after admission.
func (s *testScope) Event(Stage) {
	s.events++
	if s.panics {
		panic("observer event")
	}
}

// End records completion, optionally panicking after admission.
func (s *testScope) End(Result) {
	s.ends++
	if s.panics {
		panic("observer end")
	}
}

// valueKey gives the test independent application and observer values.
type valueKey int

// TestPreservesApplicationContext verifies fallback values, cancellation, nil contexts and suppression.
func TestPreservesApplicationContext(t *testing.T) {
	parent, cancel := context.WithTimeout(context.WithValue(t.Context(), valueKey(1), "application"), time.Minute)
	defer cancel()
	observer := testObserver{start: func(ctx context.Context, _ Operation) (context.Context, Scope) {
		return context.WithValue(ctx, valueKey(2), "span"), nil
	}, extract: func(context.Context, map[string]string) context.Context { return context.Background() }}
	ctx, scope := Start(parent, observer, Operation{})
	if ctx.Value(valueKey(1)) != "application" || ctx.Value(valueKey(2)) != "span" || ctx.Done() != parent.Done() {
		t.Fatal("observer replaced application context")
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) <= 0 {
		t.Fatal("deadline lost")
	}
	cancel()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("cancellation lost")
	}
	extracted := Extract(parent, observer, map[string]string{"traceparent": "parent"})
	if extracted.Value(valueKey(1)) != "application" || extracted.Done() != parent.Done() {
		t.Fatal("extract replaced application context")
	}
	scope.End(Result{})
	with := WithInstrumentation(parent, observer)
	if FromContext(with) == nil || FromContext(WithInstrumentation(with, nil)) != nil {
		t.Fatal("observer lookup/clearing failed")
	}
	nilObserver := testObserver{start: func(context.Context, Operation) (context.Context, Scope) { return nil, nil }, extract: func(context.Context, map[string]string) context.Context { return nil }}
	if got, _ := Start(parent, nilObserver, Operation{}); got != parent {
		t.Fatal("nil observer context replaced parent")
	}
	if got := Extract(parent, nilObserver, map[string]string{"a": "b"}); got != parent {
		t.Fatal("nil extract context replaced parent")
	}
	suppressed := event.Suppress(parent)
	if got, _ := Start(suppressed, testObserver{}, Operation{}); got != suppressed {
		t.Fatal("suppression lost")
	}
	Inject(suppressed, testObserver{}, map[string]string{})
	if got := Extract(suppressed, testObserver{}, map[string]string{"a": "b"}); got != suppressed {
		t.Fatal("suppressed extraction changed context")
	}
}

// TestPanicsAndCarrierCopies verifies isolation and atomic injection admission.
func TestPanicsAndCarrierCopies(t *testing.T) {
	observer := testObserver{start: func(context.Context, Operation) (context.Context, Scope) { panic("start") }, inject: func(_ context.Context, c map[string]string) { c["secret"] = "partial"; panic("inject") }, extract: func(_ context.Context, c map[string]string) context.Context {
		c["parent"] = "changed"
		panic("extract")
	}}
	ctx, scope := Start(t.Context(), observer, Operation{})
	if ctx != t.Context() {
		t.Fatal("panic replaced context")
	}
	scope.Event(Stage{})
	scope.End(Result{})
	carrier := map[string]string{"parent": "original"}
	Inject(ctx, observer, carrier)
	if len(carrier) != 1 || carrier["parent"] != "original" {
		t.Fatal("partial injection escaped")
	}
	if Extract(ctx, observer, carrier) != ctx || carrier["parent"] != "original" {
		t.Fatal("extract mutated carrier or context")
	}
	inner := &testScope{panics: true}
	_, scope = Start(ctx, testObserver{start: func(ctx context.Context, _ Operation) (context.Context, Scope) { return ctx, inner }}, Operation{})
	scope.Event(Stage{})
	scope.Event(Stage{})
	scope.End(Result{})
	scope.End(Result{})
	scope.Event(Stage{})
	if inner.events != 2 || inner.ends != 1 {
		t.Fatalf("callbacks: %+v", inner)
	}
}

// TestConcurrentEnd verifies exactly one terminal callback under concurrent callers.
func TestConcurrentEnd(t *testing.T) {
	inner := &testScope{}
	_, scope := Start(t.Context(), testObserver{start: func(ctx context.Context, _ Operation) (context.Context, Scope) { return ctx, inner }}, Operation{})
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { scope.Event(Stage{}); scope.End(Result{}) })
	}
	wg.Wait()
	if inner.ends != 1 {
		t.Fatalf("ended %d times", inner.ends)
	}
}

// TestClassify verifies bounded labels without leaking caller-controlled text.
func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{{nil, ""}, {errors.New("SECRET"), "error"}, {fmt.Errorf("SECRET: %w", context.Canceled), "canceled"}, {errors.Join(errors.New("SECRET"), context.DeadlineExceeded), "deadline"}} {
		if got := Classify(tc.err); got != tc.want {
			t.Fatalf("got %s, want %s", got, tc.want)
		}
	}
}

// countedContext counts ancestry visits without relying on wall-clock timing.
type countedContext struct {
	// Context supplies the original execution ancestry.
	context.Context
	// visits counts value lookups through this node.
	visits *int
}

// Value records a lookup and follows the single ancestry chain.
func (c countedContext) Value(key any) any { *c.visits++; return c.Context.Value(key) }

// TestNestedLookupIsLinear verifies nested instrumentation never duplicates context ancestry.
func TestNestedLookupIsLinear(t *testing.T) {
	visits := 0
	observer := testObserver{start: func(ctx context.Context, _ Operation) (context.Context, Scope) {
		return countedContext{Context: ctx, visits: &visits}, nil
	}}
	ctx := t.Context()
	for range 24 {
		ctx, _ = Start(ctx, observer, Operation{}) //nolint:fatcontext // Deliberately tests nested observation ancestry.
	}
	visits = 0
	if ctx.Value(valueKey(99)) != nil {
		t.Fatal("unexpected value")
	}
	if visits > 24 {
		t.Fatalf("duplicated context ancestry: %d visits", visits)
	}
}

// TestObserverCannotReplaceCancellation rejects unrelated or independently canceled contexts.
func TestObserverCannotReplaceCancellation(t *testing.T) {
	cause := errors.New("application shutdown")
	parent, cancel := context.WithCancelCause(context.WithValue(t.Context(), valueKey(1), "app"))
	defer cancel(nil)
	for _, observer := range []testObserver{
		{start: func(context.Context, Operation) (context.Context, Scope) { return context.Background(), nil }},
		{start: func(ctx context.Context, _ Operation) (context.Context, Scope) {
			other, stop := context.WithCancel(ctx)
			stop()
			return other, nil
		}},
	} {
		ctx, _ := Start(parent, observer, Operation{})
		if ctx != parent {
			t.Fatal("accepted replacement cancellation ancestry")
		}
	}
	good := testObserver{start: func(ctx context.Context, _ Operation) (context.Context, Scope) {
		return context.WithValue(ctx, valueKey(2), "span"), nil
	}}
	ctx, _ := Start(parent, good, Operation{})
	cancel(cause)
	if context.Cause(ctx) != cause {
		t.Fatal("lost application cancellation cause")
	}
}

// panicMatchError exercises a collaborator's broken error classification method.
type panicMatchError struct{}

// Error supplies a private description that classification never needs to format.
func (panicMatchError) Error() string { return "private error" }

// Is deliberately panics to verify classification isolation.
func (panicMatchError) Is(error) bool { panic("private diagnostic") }

// TestClassifyIsolatesCollaboratorPanic preserves application execution around broken errors.
func TestClassifyIsolatesCollaboratorPanic(t *testing.T) {
	if got := Classify(panicMatchError{}); got != "error" {
		t.Fatalf("classification=%q", got)
	}
}

// TestNestedObserverHelpersCompose verifies decorator observers retain both ancestry markers.
func TestNestedObserverHelpersCompose(t *testing.T) {
	inner := testObserver{start: func(ctx context.Context, _ Operation) (context.Context, Scope) {
		return context.WithValue(ctx, valueKey(2), "nested-span"), nil
	}, extract: func(ctx context.Context, _ map[string]string) context.Context {
		return context.WithValue(ctx, valueKey(3), "remote")
	}}
	outer := testObserver{start: func(ctx context.Context, op Operation) (context.Context, Scope) { return Start(ctx, inner, op) }, extract: func(ctx context.Context, carrier map[string]string) context.Context {
		return Extract(ctx, inner, carrier)
	}}
	ctx, _ := Start(t.Context(), outer, Operation{})
	if ctx.Value(valueKey(2)) != "nested-span" {
		t.Fatal("decorator lost started span context")
	}
	extracted := Extract(t.Context(), outer, map[string]string{"traceparent": "parent"})
	if extracted.Value(valueKey(3)) != "remote" {
		t.Fatal("decorator lost extracted context")
	}
}
