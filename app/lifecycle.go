package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/plugin"
)

var (
	ErrStartupFailed       = errors.New("app startup failed; create a new app instance")
	ErrShutdown            = errors.New("app has shut down")
	ErrInvalidRegistration = errors.New("plugin returned a nil registration")
)

const defaultShutdownTimeout = 30 * time.Second

type lifecyclePhase uint8

const (
	phaseNew lifecyclePhase = iota
	phaseSettingUp
	phaseSetup
	phaseBooting
	phaseBooted
	phaseStopping
	phaseStopped
	phaseFailed
)

// beginLifecycle serializes transitions without holding a mutex during callbacks.
// A waiting caller can leave when its own context expires.
func (app *App) beginLifecycle(ctx context.Context, target lifecyclePhase) (bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		app.stateMu.Lock()
		switch app.phase {
		case phaseSettingUp, phaseBooting, phaseStopping:
			done := app.phaseDone
			app.stateMu.Unlock()
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-done:
				continue
			}
		}
		if target == phaseStopping && (app.phase == phaseStopped || app.phase == phaseFailed) {
			err := app.shutdownErr
			app.stateMu.Unlock()
			return false, err
		}
		if err := app.executionErrorLocked(); err != nil {
			app.stateMu.Unlock()
			return false, err
		}
		if target == phaseSettingUp && app.phase != phaseNew {
			app.stateMu.Unlock()
			return false, nil
		}
		if target == phaseBooting {
			if app.phase == phaseNew {
				app.stateMu.Unlock()
				return false, fmt.Errorf("cannot boot the framework before setting it up; did you forget to call Setup()")
			}
			if app.phase == phaseBooted {
				app.stateMu.Unlock()
				return false, nil
			}
		}
		app.phase = target
		app.phaseDone = make(chan struct{})
		app.stateMu.Unlock()
		return true, nil
	}
}

// finishLifecycle records the completed phase and releases waiting callers.
func (app *App) finishLifecycle(phase lifecyclePhase) {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	app.phase = phase
	close(app.phaseDone)
}

// Setup freezes registrations and initializes plugins in dependency order.
// Failure is terminal and cleans up every plugin whose registration was entered.
func (app *App) Setup(ctx context.Context) error {
	run, err := app.beginLifecycle(ctx, phaseSettingUp)
	if !run {
		return err
	}
	action := app.lifecycleAction(ctx, "setup")
	ctx = action.Context(ctx)
	defer app.recoverStartup(ctx, action)
	if err := app.setup(ctx); err != nil {
		action.Finish(ctx, err)
		return app.failStartup(ctx, err)
	}
	app.finishStartup(ctx, phaseSetup, action)
	return nil
}

// setup orders plugins by dependency and registers their components, tracking
// each plugin before registration so it can be cleaned up even if registration fails.
func (app *App) setup(ctx context.Context) error {
	err := app.initPlugins()
	if err != nil {
		return err
	}
	if err := app.validatePluginRequirements(); err != nil {
		return err
	}
	if err := app.initTranslations(ctx); err != nil {
		return err
	}
	for _, p := range app.plugins {
		if err := ctx.Err(); err != nil {
			return err
		}
		app.started = append(app.started, p)
		if err := app.runPluginAction(ctx, p, "register", func(ctx context.Context) error {
			registration, err := p.Register(ctx, app.forPlugin(p))
			if err != nil {
				return fmt.Errorf("register plugin %q: %w", p.Name(), err)
			}
			if registration == nil {
				return fmt.Errorf("register plugin %q: %w", p.Name(), ErrInvalidRegistration)
			}
			return app.registerPluginComponents(p.Name(), registration)
		}); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// registerPluginComponents adds a plugin's components under its namespace while
// holding the state mutex, stopping at the first registration error.
func (app *App) registerPluginComponents(namespace string, r *plugin.Registration) error {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	if err := app.registerMigrationForNamespace(namespace, r.Migrations...); err != nil {
		return err
	}
	if err := app.registerCommandForNamespace(namespace, r.Cmds...); err != nil {
		return err
	}
	if err := app.registerSeederForNamespace(namespace, r.Seeders...); err != nil {
		return err
	}
	return app.registerJobForNamespace(namespace, r.Jobs...)
}

// Boot runs plugin startup after all components have been registered.
func (app *App) Boot(ctx context.Context) error {
	run, err := app.beginLifecycle(ctx, phaseBooting)
	if !run {
		return err
	}
	action := app.lifecycleAction(ctx, "boot")
	ctx = action.Context(ctx)
	defer app.recoverStartup(ctx, action)
	for _, p := range app.plugins {
		if err := ctx.Err(); err != nil {
			action.Finish(ctx, err)
			return app.failStartup(ctx, err)
		}
		if err := app.runPluginAction(ctx, p, "boot", func(ctx context.Context) error { return p.Boot(ctx, app.forPlugin(p)) }); err != nil {
			cause := fmt.Errorf("boot plugin %q: %w", p.Name(), err)
			action.Finish(ctx, cause)
			return app.failStartup(ctx, cause)
		}
	}
	if err := ctx.Err(); err != nil {
		action.Finish(ctx, err)
		return app.failStartup(ctx, err)
	}
	app.finishStartup(ctx, phaseBooted, action)
	return nil
}

// failStartup cleans up plugins with a fresh timeout independent of ctx's
// cancellation, then records a terminal failure that includes any cleanup errors.
func (app *App) failStartup(ctx context.Context, cause error) error {
	app.stateMu.Lock()
	app.startupErr = cause
	app.phase = phaseStopping
	app.stateMu.Unlock()
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultShutdownTimeout)
	defer cancel()
	cleanupErr := app.cleanupPlugins(cleanupCtx)
	cleanupErr = errors.Join(cleanupErr, app.events.Close(cleanupCtx))
	app.stateMu.Lock()
	app.shutdownErr = cleanupErr
	startupErr := errors.Join(cause, cleanupErr)
	app.startupErr = startupErr
	app.stateMu.Unlock()
	app.finishLifecycle(phaseFailed)
	return startupErr
}

// Shutdown invokes plugin cleanup once in reverse dependency order. The context
// budget includes waiting for an active lifecycle operation. Hooks must honor ctx.
// Stop workers and the caller-owned scheduler before releasing plugin resources.
func (app *App) Shutdown(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	app.MarkUnready()
	ctx, cancel := context.WithTimeout(ctx, defaultShutdownTimeout)
	defer cancel()
	run, err := app.beginLifecycle(ctx, phaseStopping)
	if !run {
		return err
	}
	action := app.lifecycleAction(ctx, "shutdown")
	ctx = action.Context(ctx)
	cleanupErr := app.cleanupPlugins(ctx)
	drainErr := app.events.CloseWithFinal(ctx, hostAppNamespace, func(drainErr error) any {
		return action.Result(errors.Join(cleanupErr, drainErr))
	})
	err = errors.Join(cleanupErr, drainErr)
	app.stateMu.Lock()
	app.shutdownErr = err
	app.stateMu.Unlock()
	app.finishLifecycle(phaseStopped)
	var panicked *pluginCleanupPanicError
	if errors.As(err, &panicked) {
		panic(panicked.value)
	}
	return err
}

// cleanupPlugins invokes shutdown hooks in reverse registration order and joins
// all hook errors with any context error. Hooks must honor ctx.
func (app *App) cleanupPlugins(ctx context.Context) error {
	owners := make([]string, 0, len(app.plugins))
	for _, p := range app.plugins {
		owners = append(owners, p.Name())
	}
	if err := app.events.CloseOwners(ctx, owners...); err != nil {
		return fmt.Errorf("stop plugin event listeners: %w", err)
	}
	var errs []error
	for i := len(app.started) - 1; i >= 0; i-- {
		p := app.started[i]
		if hook, ok := p.(plugin.Shutdowner); ok {
			if err := app.runPluginCleanup(ctx, p, hook); err != nil {
				errs = append(errs, fmt.Errorf("shutdown plugin %q: %w", p.Name(), err))
			}
		}
	}
	return errors.Join(append(errs, ctx.Err())...)
}

// executionError returns the startup or shutdown error that prevents execution,
// reading lifecycle state under the state mutex.
func (app *App) executionError() error {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	return app.executionErrorLocked()
}

// executionErrorLocked returns the error that prevents execution, if any.
// The caller must hold app.stateMu.
func (app *App) executionErrorLocked() error {
	if app.startupErr != nil {
		return errors.Join(ErrStartupFailed, app.startupErr)
	}
	if app.phase == phaseStopping || app.phase == phaseStopped {
		return ErrShutdown
	}
	return nil
}

// isSetup reports whether setup has completed and boot is pending, in progress,
// or complete, reading lifecycle state under the state mutex.
func (app *App) isSetup() bool {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	return app.phase == phaseSetup || app.phase == phaseBooting || app.phase == phaseBooted
}
