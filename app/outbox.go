package app

import (
	"context"
	"database/sql"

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
	id = uuid.NewString()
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
	if options.ErrorHandler == nil {
		options.ErrorHandler = func(err error) { app.logger.Error("outbox relay failed", "err", err) }
	}
	return app.outbox.Relay(ctx, app.queue, options)
}
