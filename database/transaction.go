package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
)

// ErrInvalidTransaction identifies an absent beginner or transaction callback.
var ErrInvalidTransaction = errors.New("invalid transaction scope")

// DBTX is the SQL executor accepted by repositories using pools, connections, or transactions.
type DBTX interface {
	// ExecContext executes a statement without returning rows.
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	// QueryContext executes a query whose rows the caller must close.
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	// QueryRowContext executes a query returning at most one row.
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Beginner starts a transaction on a caller-owned database pool or connection.
type Beginner interface {
	// BeginTx begins a transaction governed by ctx and the optional SQL options.
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

// WithTx owns the transaction it begins, committing only if fn succeeds and ctx
// remains active. It never closes db. All transactional work must use the passed
// executor, close its rows, and finish before fn returns. The executor must not be
// retained. No callback retry, implicit nesting, or savepoint handling is provided.
// Callback panics propagate unchanged after rollback; rollback errors during a
// panic are discarded. Observed cleanup errors are joined with the primary error.
// After cancellation, database/sql may roll back asynchronously and discard a
// connection depending on driver support; its automatic rollback errors are not
// observable here. Borrowed connection reuse after cancellation is not guaranteed.
// Callers should supply a deadline and make callback work honor ctx.
func WithTx(ctx context.Context, db Beginner, opts *sql.TxOptions, fn func(context.Context, DBTX) error) (err error) {
	if reflectutil.IsNil(db) || fn == nil {
		return ErrInvalidTransaction
	}
	if opts != nil {
		copied := *opts
		opts = &copied
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("rollback transaction: %w", rollbackErr))
		}
	}()
	if err := fn(ctx, tx); err != nil {
		return fmt.Errorf("transaction callback: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("transaction context: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}
