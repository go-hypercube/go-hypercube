package plugin

import (
	"context"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/outbox"
)

// DispatchTx records namespaced delivery intent; the caller owns transaction settlement.
func (app *App) DispatchTx(ctx context.Context, tx database.DBTX, name string, data []byte, config job.DispatchConfig) (string, error) {
	if app.dispatchTx == nil {
		return "", outbox.ErrUnavailable
	}
	return app.dispatchTx(ctx, tx, name, data, config)
}
