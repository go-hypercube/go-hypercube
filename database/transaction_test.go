package database

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

// transactionMock opens an isolated SQL driver mock and verifies all ownership expectations.
func transactionMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()); require.NoError(t, mock.ExpectationsWereMet()) })
	mock.ExpectClose()
	mock.MatchExpectationsInOrder(false)
	return db, mock
}

// TestWithTxCommit verifies commit, context propagation, and executor lifetime.
func TestWithTxCommit(t *testing.T) {
	db, mock := transactionMock(t)
	mock.ExpectBegin()
	mock.ExpectExec("INSERT").WithArgs(7).WillReturnResult(sqlmock.NewResult(7, 1))
	mock.ExpectCommit()
	var captured DBTX
	err := WithTx(t.Context(), db, nil, func(ctx context.Context, tx DBTX) error {
		require.Equal(t, t.Context(), ctx)
		captured = tx
		_, err := tx.ExecContext(ctx, "INSERT", 7)
		return err
	})
	require.NoError(t, err)
	_, err = captured.ExecContext(t.Context(), "INSERT", 8)
	require.ErrorIs(t, err, sql.ErrTxDone)
}

// TestWithTxCallbackError verifies rollback preserves callback identity.
func TestWithTxCallbackError(t *testing.T) {
	db, mock := transactionMock(t)
	mock.ExpectBegin()
	mock.ExpectRollback()
	failure := errors.New("callback")
	require.ErrorIs(t, WithTx(t.Context(), db, nil, func(context.Context, DBTX) error { return failure }), failure)
}

// TestWithTxBeginError ensures a failed begin never invokes the callback.
func TestWithTxBeginError(t *testing.T) {
	db, mock := transactionMock(t)
	failure := errors.New("begin")
	mock.ExpectBegin().WillReturnError(failure)
	require.ErrorIs(t, WithTx(t.Context(), db, nil, func(context.Context, DBTX) error { t.Fatal("called after begin failure"); return nil }), failure)
}

// TestWithTxCommitError preserves a failed commit's underlying cause.
func TestWithTxCommitError(t *testing.T) {
	db, mock := transactionMock(t)
	failure := errors.New("commit")
	mock.ExpectBegin()
	mock.ExpectCommit().WillReturnError(failure)
	require.ErrorIs(t, WithTx(t.Context(), db, nil, func(context.Context, DBTX) error { return nil }), failure)
}

// TestWithTxRollbackError keeps both the callback and cleanup failures.
func TestWithTxRollbackError(t *testing.T) {
	db, mock := transactionMock(t)
	failure, cleanup := errors.New("callback"), errors.New("rollback")
	mock.ExpectBegin()
	mock.ExpectRollback().WillReturnError(cleanup)
	err := WithTx(t.Context(), db, nil, func(context.Context, DBTX) error { return failure })
	require.ErrorIs(t, err, failure)
	require.ErrorIs(t, err, cleanup)
}

// TestWithTxPanic rolls back and preserves the exact panic value.
func TestWithTxPanic(t *testing.T) {
	db, mock := transactionMock(t)
	mock.ExpectBegin()
	mock.ExpectRollback()
	marker := &struct{ message string }{"panic"}
	require.PanicsWithValue(t, marker, func() {
		_ = WithTx(t.Context(), db, nil, func(context.Context, DBTX) error { panic(marker) })
	})
}

// TestWithTxCancellation prevents a successful callback from committing after cancellation.
func TestWithTxCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, mock := transactionMock(t)
		mock.ExpectBegin()
		mock.ExpectRollback()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		err := WithTx(ctx, db, nil, func(context.Context, DBTX) error { cancel(); return nil })
		require.ErrorIs(t, err, context.Canceled)
		synctest.Wait()
	})
}

// TestWithTxInvalidInput rejects absent callbacks and nil handles before beginning.
func TestWithTxInvalidInput(t *testing.T) {
	fn := func(context.Context, DBTX) error { return nil }
	var db *sql.DB
	for _, beginner := range []Beginner{nil, db} {
		require.ErrorIs(t, WithTx(t.Context(), beginner, nil, fn), ErrInvalidTransaction)
	}
	db, _ = transactionMock(t)
	require.ErrorIs(t, WithTx(t.Context(), db, nil, nil), ErrInvalidTransaction)
}

// TestWithTxConnectionOwnership verifies the caller can reuse its borrowed connection.
func TestWithTxConnectionOwnership(t *testing.T) {
	db, mock := transactionMock(t)
	conn, err := db.Conn(t.Context())
	require.NoError(t, err)
	defer func() { require.NoError(t, conn.Close()) }()
	mock.ExpectBegin()
	mock.ExpectCommit()
	mock.ExpectExec("UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, WithTx(t.Context(), conn, &sql.TxOptions{Isolation: sql.LevelSerializable}, func(context.Context, DBTX) error { return nil }))
	_, err = conn.ExecContext(t.Context(), "UPDATE")
	require.NoError(t, err)
}

// recordingBeginner observes the options copied at the public BeginTx boundary.
type recordingBeginner struct {
	// db supplies real transaction state through the mock driver.
	db *sql.DB
	// options holds the options passed by WithTx.
	options *sql.TxOptions
}

// BeginTx records the options before beginning a transaction.
func (b *recordingBeginner) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	b.options = opts
	return b.db.BeginTx(ctx, opts)
}

// TestWithTxOptions verifies values are preserved without aliasing caller options.
func TestWithTxOptions(t *testing.T) {
	db, mock := transactionMock(t)
	mock.ExpectBegin()
	mock.ExpectCommit()
	b := &recordingBeginner{db: db}
	opts := &sql.TxOptions{Isolation: sql.LevelSerializable, ReadOnly: true}
	require.NoError(t, WithTx(t.Context(), b, opts, func(context.Context, DBTX) error { return nil }))
	require.Equal(t, opts, b.options)
	require.NotSame(t, opts, b.options)
}

// TestWithTxBorrowedConnectionCancellation allows database/sql's rollback to win
// and verifies that its driver-dependent discard is reported without a commit.
func TestWithTxBorrowedConnectionCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, mock := transactionMock(t)
		conn, err := db.Conn(t.Context())
		require.NoError(t, err)
		mock.ExpectBegin()
		mock.ExpectRollback()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		err = WithTx(ctx, conn, nil, func(context.Context, DBTX) error {
			cancel()
			synctest.Wait() // database/sql completes automatic rollback and discard.
			return nil
		})
		require.ErrorIs(t, err, context.Canceled)
		_, err = conn.ExecContext(t.Context(), "UPDATE")
		require.ErrorIs(t, err, sql.ErrConnDone)
		require.ErrorIs(t, conn.Close(), sql.ErrConnDone)
	})
}
