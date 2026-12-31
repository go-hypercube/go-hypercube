package app

import (
	"context"
	"database/sql"
	"log/slog"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/go-hypercube/go-hypercube/observe"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/outbox"
	"github.com/google/uuid"
)

// DispatchTx records framework job intent; durability requires the caller's commit.
func (app *App) DispatchTx(ctx context.Context, tx database.DBTX, name string, data []byte, config job.DispatchConfig) (string, error) {
	return app.dispatchTx(ctx, tx, hostAppNamespace, name, data, config)
}

// dispatchTx records a namespaced job without queue I/O or transaction settlement.
func (app *App) dispatchTx(ctx context.Context, executor database.DBTX, namespace, name string, data []byte, config job.DispatchConfig) (id string, err error) {
	id = uuid.NewString()
	recordingID := id
	recordingScope := ""
	if app.outbox != nil {
		recordingScope = app.outbox.Scope()
	}
	action := observation.BeginInstrumented(ctx, app.eventClient(namespace), app.instrumentation, observe.Operation{Component: "outbox", Name: "record", Kind: observe.KindInternal, Namespace: namespace}, "record", func(op event.Operation) any {
		phase := "recording"
		if op.Status == event.Completed {
			phase = "recorded_uncommitted"
		}
		if op.Status == event.Failed {
			phase = "record_failed"
		}
		return outbox.Notification{Operation: op, Phase: phase, Scope: recordingScope, MessageID: recordingID, Namespace: namespace, JobName: name}
	})
	ctx = action.Context(ctx)
	defer action.End(ctx, &err)
	defer func() {
		if recover() != nil {
			err = outbox.ErrInvalidIntent
		}
		if err != nil {
			id = ""
			err = protectedDiagnostic("transactional_dispatch_failed", err)
		}
	}()
	if err := app.executionError(); err != nil {
		return "", err
	}
	if app.outbox == nil {
		return "", outbox.ErrUnavailable
	}
	tx, ok := executor.(*sql.Tx)
	if !ok || tx == nil {
		return "", outbox.ErrTransactionRequired
	}
	msg, err := app.prepareDispatch(ctx, namespace, name, data, config, id, nil)
	if err != nil {
		return "", err
	}
	if err := app.outbox.Add(ctx, tx, msg); err != nil {
		return "", err
	}
	return id, nil
}

// RelayOutbox blocks until cancellation and completion of bounded settlement.
// Its caller must cancel and wait before shutting down the app or dependencies.
func (app *App) RelayOutbox(ctx context.Context, options outbox.RelayOptions) error {
	if err := app.executionError(); err != nil {
		return err
	}
	if app.outbox == nil {
		return outbox.ErrUnavailable
	}
	original := options.Observer
	options.Observer = func(ctx context.Context, n outbox.Notification) {
		_ = app.Events().Publish(ctx, n)
		if n.Status == event.Failed {
			app.logger.LogAttrs(ctx, slog.LevelWarn, "outbox relay transition", slog.String("scope", n.Scope), slog.String("message_id", n.MessageID), slog.Int64("attempt", n.Attempt), slog.String("operation", n.Phase), slog.String("reason", n.Reason), slog.Duration("retry_delay", n.RetryDelay))
		}
		if original != nil {
			original(ctx, n)
		}
	}
	if options.ErrorHandler == nil {
		options.ErrorHandler = func(error) {}
	}
	ctx = observe.WithInstrumentation(ctx, app.instrumentation)
	action := observation.BeginInstrumented(ctx, app.Events(), app.instrumentation, observe.Operation{Component: "outbox", Name: "relay", Kind: observe.KindInternal}, "relay", func(op event.Operation) any {
		return outbox.Notification{Operation: op, Phase: "relay", Scope: app.outbox.Scope()}
	})
	ctx = action.Context(ctx)
	var result error
	defer action.End(ctx, &result)
	result = app.outbox.Relay(ctx, app.queue, options)
	return result
}

// Outbox returns the configured store, or nil when transactional dispatch is disabled.
func (app *App) Outbox() *outbox.Store { return app.outbox }

// ReencryptOutbox rewrites retained encrypted intents and protected job snapshots.
// It does not start workers or relays.
func (app *App) ReencryptOutbox(ctx context.Context, options outbox.ReencryptOptions) (outbox.ReencryptReport, error) {
	if app.outbox == nil {
		return outbox.ReencryptReport{}, outbox.ErrUnavailable
	}
	options.JobProtector = app.payloadProtector
	return app.outbox.Reencrypt(ctx, options)
}
