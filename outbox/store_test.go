package outbox

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/queue"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// testStore opens isolated, persistent SQLite storage for recovery tests.
func testStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "outbox.db")+"?_busy_timeout=5000&_journal_mode=WAL")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	p, err := payload.New(payload.Options{ActiveKeyID: "a", Keys: map[string][]byte{"a": make([]byte, 32)}})
	require.NoError(t, err)
	s, err := New(db, database.SQLite, "test", p)
	require.NoError(t, err)
	require.NoError(t, s.Migrate(t.Context()))
	return s, db
}

// TestAtomicIntent verifies that only committed, encrypted intent survives.
func TestAtomicIntent(t *testing.T) {
	s, db := testStore(t)
	msg := &queue.Message{ID: "message", QueueName: "jobs", JobName: "send", Payload: []byte("PRIVATE_PAYLOAD"), Extra: []byte("PRIVATE_EXTRA")}
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, s.Add(t.Context(), tx, msg))
	require.NoError(t, tx.Rollback())
	_, err = s.Lookup(t.Context(), msg.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)
	tx, err = db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, s.Add(t.Context(), tx, msg))
	require.NoError(t, tx.Commit())
	record, err := s.Lookup(t.Context(), msg.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", record.State)
	var ciphertext []byte
	require.NoError(t, db.QueryRowContext(context.Background(), "SELECT intent FROM hypercube_outbox").Scan(&ciphertext))
	require.NotContains(t, string(ciphertext), "PRIVATE")
}

// TestMySQLUsesTransactionalEngine prevents server defaults from weakening atomicity.
func TestMySQLUsesTransactionalEngine(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	p, err := payload.New(payload.Options{ActiveKeyID: "a", Keys: map[string][]byte{"a": make([]byte, 32)}})
	require.NoError(t, err)
	s, err := New(db, database.MySQL, "test", p)
	require.NoError(t, err)
	mock.ExpectExec(`(?s)CREATE TABLE IF NOT EXISTS hypercube_outbox .*ENGINE=InnoDB`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT COUNT`).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	require.NoError(t, s.Migrate(t.Context()))
	require.NoError(t, mock.ExpectationsWereMet())
	mock.ExpectClose()
}

// TestBusinessRollback covers business writes, intent insertion, panic and cancellation together.
func TestBusinessRollback(t *testing.T) {
	s, db := testStore(t)
	_, err := db.ExecContext(t.Context(), `CREATE TABLE business (id INTEGER PRIMARY KEY AUTOINCREMENT, reference TEXT NOT NULL)`)
	require.NoError(t, err)
	for _, mode := range []string{"error", "panic", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			run := func() {
				err := database.WithTx(ctx, db, nil, func(ctx context.Context, executor database.DBTX) error {
					_, err := executor.ExecContext(ctx, `INSERT INTO business(reference) VALUES ('order')`)
					require.NoError(t, err)
					require.NoError(t, s.Add(ctx, executor.(*sql.Tx), &queue.Message{ID: mode, QueueName: "jobs", JobName: "send"}))
					switch mode {
					case "panic":
						panic("rollback")
					case "cancel":
						cancel()
						return nil
					default:
						return errors.New("rollback")
					}
				})
				require.Error(t, err)
			}
			if mode == "panic" {
				require.Panics(t, run)
			} else {
				run()
			}
			var n int
			require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM business`).Scan(&n))
			require.Zero(t, n)
			_, err = s.Lookup(t.Context(), mode)
			require.ErrorIs(t, err, sql.ErrNoRows)
		})
	}
}
