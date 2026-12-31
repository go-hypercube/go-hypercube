package app

import (
	"context"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/go-hypercube/go-hypercube/observe"
)

// migrationBatchKey scopes nested migration helpers to their public invocation.
type migrationBatchKey struct{}

// migrationProgress is private, serial execution state, never exposed to listeners.
type migrationProgress struct {
	// id links item notifications to the outer batch.
	id string
	// completed counts confirmed commits across all nested namespace helpers.
	completed int
}

// beginMigrationBatch emits one batch pair, suppressing duplicate nested wrappers.
func (app *App) beginMigrationBatch(ctx context.Context, name, namespace, direction, target string) (context.Context, *observation.Action) {
	if ctx.Value(migrationBatchKey{}) != nil {
		return ctx, nil
	}
	progress := &migrationProgress{}
	source := namespace
	if source == "" {
		source = hostAppNamespace
	}
	action := observation.BeginInstrumented(ctx, app.events.Client(source), app.instrumentation, observe.Operation{Component: "migration", Name: name, Kind: observe.KindInternal, Namespace: namespace}, name, func(op event.Operation) any {
		progress.id = op.ID
		return migration.BatchEvent{Operation: op, Namespace: namespace, Direction: direction, Target: target, Completed: progress.completed}
	})
	return context.WithValue(action.Context(ctx), migrationBatchKey{}, progress), action
}

// runMigration publishes item outcomes only after the store reports commit success.
func (app *App) runMigration(ctx context.Context, namespace string, m *migration.Migration, direction string) (err error) {
	progress, _ := ctx.Value(migrationBatchKey{}).(*migrationProgress)
	batchID := ""
	if progress != nil {
		batchID = progress.id
	}
	notificationCtx := context.WithValue(ctx, migrationBatchKey{}, nil)
	action := observation.BeginInstrumented(notificationCtx, app.events.Client(namespace), app.instrumentation, observe.Operation{Component: "migration", Name: m.Name(), Kind: observe.KindInternal, Namespace: namespace}, direction, func(op event.Operation) any {
		return migration.Event{Operation: op, Namespace: namespace, Name: m.Name(), Direction: direction, BatchID: batchID}
	})
	ctx = context.WithValue(action.Context(notificationCtx), migrationBatchKey{}, progress)
	defer action.End(notificationCtx, &err)
	if direction == "up" {
		err = app.dbStore().ApplyMigration(ctx, namespace, m.Name(), m.Up)
	} else {
		err = app.dbStore().RevertMigration(ctx, namespace, m.Name(), m.Down)
	}
	if err == nil && progress != nil {
		progress.completed++
	}
	if err != nil {
		return &migrationExecutionError{cause: err}
	}
	return err
}

// migrationExecutionError retains caller diagnostics while keeping SQL and driver
// details out of item, batch and enclosing operation notifications.
type migrationExecutionError struct {
	// cause preserves the original store error for Error and errors.Is/As.
	cause error
}

// Error preserves the migration caller's original diagnostic text.
func (e *migrationExecutionError) Error() string { return e.cause.Error() }

// Unwrap preserves inspection of the underlying storage error.
func (e *migrationExecutionError) Unwrap() error { return e.cause }

// ObservationMessage excludes statements, literals and driver-provided details.
func (e *migrationExecutionError) ObservationMessage() string { return "migration execution failed" }
