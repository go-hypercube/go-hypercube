package app

import (
	"context"
	"fmt"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/go-hypercube/go-hypercube/observe"
	"github.com/go-hypercube/go-hypercube/plugin"
)

// lifecycleAction starts a notification pair for an actual lifecycle transition.
func (app *App) lifecycleAction(ctx context.Context, name string) *observation.Action {
	return observation.BeginInstrumented(ctx, app.Events(), app.instrumentation, observe.Operation{Component: "lifecycle", Name: name, Kind: observe.KindInternal, Namespace: hostAppNamespace}, name, func(op event.Operation) any { return LifecycleEvent{Operation: op} })
}

// finishStartup commits successful startup state before publishing completion.
func (app *App) finishStartup(ctx context.Context, phase lifecyclePhase, action *observation.Action) {
	app.finishLifecycle(phase)
	action.Finish(ctx, nil)
}

// runPluginAction observes a callback without changing its result or panic behavior.
func (app *App) runPluginAction(ctx context.Context, p plugin.Plugin, name string, run func(context.Context) error) (err error) {
	action := observation.BeginInstrumented(ctx, app.events.Client(p.Name()), app.instrumentation, observe.Operation{Component: "plugin", Name: name, Kind: observe.KindInternal, Namespace: p.Name()}, name, func(op event.Operation) any { return plugin.LifecycleEvent{Operation: op, Name: p.Name()} })
	defer action.End(ctx, &err)
	return run(action.Context(ctx))
}

// recoverStartup is deferred by startup transitions to finish ownership cleanup
// and release lifecycle waiters before propagating the original plugin panic.
func (app *App) recoverStartup(ctx context.Context, action *observation.Action) {
	if value := recover(); value != nil {
		cause := fmt.Errorf("startup plugin panicked: %v", value)
		action.Finish(ctx, cause)
		_ = app.failStartup(ctx, cause)
		panic(value)
	}
}

// pluginCleanupPanicError retains a cleanup panic until observers and lifecycle
// state have been finalized, so shutdown can preserve the original panic value.
type pluginCleanupPanicError struct {
	// value is the exact value recovered from a plugin cleanup callback.
	value any
}

// Error describes the failed callback without changing its retained panic value.
func (e *pluginCleanupPanicError) Error() string {
	return fmt.Sprintf("plugin cleanup panicked: %v", e.value)
}

// runPluginCleanup observes cleanup and defers panic propagation until teardown
// has joined listeners and released the lifecycle transition's waiters.
func (app *App) runPluginCleanup(ctx context.Context, p plugin.Plugin, hook plugin.Shutdowner) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = &pluginCleanupPanicError{value: value}
		}
	}()
	return app.runPluginAction(ctx, p, "shutdown", func(ctx context.Context) error { return hook.Shutdown(ctx, app.forPlugin(p)) })
}
