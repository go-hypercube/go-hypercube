package app

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/go-hypercube/go-hypercube/event"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/outbox"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// TestTransactionalDispatch preserves namespace, atomicity and queue-free recording.
func TestTransactionalDispatch(t *testing.T) {
	a, _ := newMockApp(t, "")
	notifications := make(chan outbox.Notification, 64)
	_, errObserve := a.Events().Observe(event.ListenerOptions{Name: "outbox-recording"}, func(_ context.Context, e event.Envelope) error {
		if n, ok := e.Data.(outbox.Notification); ok {
			notifications <- n
		}
		return nil
	})
	require.NoError(t, errObserve)
	q := &dispatchQueue{}
	a.queue = q
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "app.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	a.database = db
	a.dialect = database.SQLite
	a.payloadProtector = testProtector(t, "test")
	store, err := outbox.New(db, database.SQLite, "app", a.payloadProtector)
	require.NoError(t, err)
	require.NoError(t, store.Migrate(t.Context()))
	a.outbox = store
	require.NoError(t, a.RegisterJob(&workerJob{name: "send"}))
	_, err = a.DispatchTx(t.Context(), db, "send", nil, job.DispatchConfig{})
	require.ErrorIs(t, err, outbox.ErrTransactionRequired)
	failure := errors.New("rollback")
	var id string
	err = database.WithTx(t.Context(), db, nil, func(ctx context.Context, tx database.DBTX) error {
		id, err = a.DispatchTx(ctx, tx, "send", []byte("secret"), job.DispatchConfig{})
		require.NoError(t, err)
		return failure
	})
	require.ErrorIs(t, err, failure)
	_, err = store.Lookup(t.Context(), id)
	require.ErrorIs(t, err, sql.ErrNoRows)
	err = database.WithTx(t.Context(), db, nil, func(ctx context.Context, tx database.DBTX) error {
		var e error
		id, e = a.DispatchTx(ctx, tx, "send", nil, job.DispatchConfig{})
		return e
	})
	require.NoError(t, err)
	record, err := store.Lookup(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, "pending", record.State)
	require.Empty(t, q.messages)
	pluginScope := a.forPlugin(&fakePlugin{name: "other"})
	err = database.WithTx(t.Context(), db, nil, func(ctx context.Context, tx database.DBTX) error {
		_, err := pluginScope.DispatchTx(ctx, tx, "send", nil, job.DispatchConfig{})
		return err
	})
	require.ErrorIs(t, err, job.ErrDispatchUnavailable)
	require.NoError(t, a.Shutdown(t.Context()))
	close(notifications)
	recorded := 0
	for n := range notifications {
		require.NotEqual(t, "committed", n.Phase)
		require.NotEqual(t, "sent", n.Phase)
		if n.Phase == "recorded_uncommitted" {
			require.Equal(t, "app", n.Scope)
			recorded++
		}
	}
	require.Equal(t, 2, recorded)
}

// TestRecordingFailureKeepsCorrelation labels recording as provisional and retains identity on errors.
func TestRecordingFailureKeepsCorrelation(t *testing.T) {
	a, _ := newMockApp(t, "")
	events := make(chan outbox.Notification, 4)
	_, err := a.Events().Observe(event.ListenerOptions{Name: "outbox-test"}, func(_ context.Context, e event.Envelope) error {
		if n, ok := e.Data.(outbox.Notification); ok {
			events <- n
		}
		return nil
	})
	require.NoError(t, err)
	_, err = a.DispatchTx(t.Context(), nil, "missing", nil, job.DispatchConfig{})
	require.ErrorIs(t, err, outbox.ErrUnavailable)
	require.NoError(t, a.Shutdown(t.Context()))
	first, last := <-events, <-events
	require.NotEmpty(t, first.MessageID)
	require.Equal(t, first.MessageID, last.MessageID)
	require.Equal(t, "recording", first.Phase)
	require.Equal(t, "record_failed", last.Phase)
}
