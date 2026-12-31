package outbox

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/go-hypercube/go-hypercube/appkey"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/stretchr/testify/require"
)

// TestReencryptRetained validates purpose separation, nested rotation, dry-run and reruns.
func TestReencryptRetained(t *testing.T) {
	s, db := testStore(t)
	reencryptContract(t, s, db)
}

// reencryptContract covers retained and nested rotation across supported SQL dialects.
func reencryptContract(t *testing.T, s *Store, db *sql.DB) {
	t.Helper()
	a := bytes.Repeat([]byte{1}, 32)
	b := bytes.Repeat([]byte{2}, 32)
	old, _ := appkey.New(a)
	next, _ := appkey.New(b, a)
	retired, _ := appkey.New(b)
	protect := func(r *appkey.Ring, purpose string) *payload.Protector {
		k, e := r.Derive(purpose)
		require.NoError(t, e)
		p, e := payload.FromKeys(k, false)
		require.NoError(t, e)
		return p
	}
	s.protector = protect(old, "outbox-intent")
	jobs := protect(old, "job-payload")
	m := payload.Metadata{MessageID: "message", QueueName: "jobs", JobName: "send"}
	body, err := jobs.Seal(t.Context(), m, []byte("PRIVATE"))
	require.NoError(t, err)
	msg := &queue.Message{ID: m.MessageID, QueueName: m.QueueName, JobName: m.JobName, Payload: body, PayloadEncoding: 1}
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, s.Add(t.Context(), tx, msg))
	require.NoError(t, tx.Commit())
	s.protector = protect(next, "outbox-intent")
	jobs = protect(next, "job-payload")
	var original []byte
	require.NoError(t, db.QueryRowContext(t.Context(), s.dialect.Bind("SELECT intent FROM hypercube_outbox WHERE scope=?"), s.scope).Scan(&original))
	before, err := s.Lookup(t.Context(), m.MessageID)
	require.NoError(t, err)
	report, err := s.Reencrypt(t.Context(), ReencryptOptions{DryRun: true, BatchSize: 1, JobProtector: jobs})
	require.NoError(t, err)
	require.EqualValues(t, 1, report.WouldUpdate)
	require.Zero(t, report.Updated)
	var unchanged []byte
	require.NoError(t, db.QueryRowContext(t.Context(), s.dialect.Bind("SELECT intent FROM hypercube_outbox WHERE scope=?"), s.scope).Scan(&unchanged))
	require.Equal(t, original, unchanged, "dry run changed retained ciphertext")
	report, err = s.Reencrypt(t.Context(), ReencryptOptions{BatchSize: 1, JobProtector: jobs})
	require.NoError(t, err)
	require.EqualValues(t, 1, report.Updated)
	report, err = s.Reencrypt(t.Context(), ReencryptOptions{JobProtector: jobs})
	require.NoError(t, err)
	require.Zero(t, report.Updated)
	var cipher []byte
	require.NoError(t, db.QueryRowContext(t.Context(), s.dialect.Bind("SELECT intent FROM hypercube_outbox WHERE scope=?"), s.scope).Scan(&cipher))
	after, err := s.Lookup(t.Context(), m.MessageID)
	require.NoError(t, err)
	require.Equal(t, before, after, "rotation changed delivery metadata")
	plain, err := protect(retired, "outbox-intent").OpenIntent(t.Context(), s.scope, m.MessageID, cipher)
	require.NoError(t, err)
	var snapshot intent
	require.NoError(t, json.Unmarshal(plain, &snapshot))
	got, err := protect(retired, "job-payload").Open(t.Context(), m, snapshot.Message.Payload)
	require.NoError(t, err)
	require.Equal(t, "PRIVATE", string(got))
	_, err = db.ExecContext(t.Context(), s.dialect.Bind("UPDATE hypercube_outbox SET state='leased' WHERE scope=?"), s.scope)
	require.NoError(t, err)
	report, err = s.Reencrypt(t.Context(), ReencryptOptions{JobProtector: jobs})
	require.ErrorIs(t, err, ErrRotationIncomplete)
	require.EqualValues(t, 1, report.Skipped)
}

// TestLiveReencrypt exercises retained and nested ciphertext on configured SQL servers.
func TestLiveReencrypt(t *testing.T) {
	for _, tc := range []struct {
		// env names the connection string.
		env string
		// driver identifies the registered SQL driver.
		driver string
		// dialect selects the SQL syntax.
		dialect database.Dialect
	}{{"POSTGRES_DSN", "pgx", database.Postgres}, {"MYSQL_DSN", "mysql", database.MySQL}} {
		t.Run(tc.env, func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if dsn == "" {
				t.Skip("set " + tc.env)
			}
			db, err := sql.Open(tc.driver, dsn)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			require.NoError(t, db.PingContext(ctx))
			p, err := payload.New(payload.Options{ActiveKeyID: "a", Keys: map[string][]byte{"a": make([]byte, 32)}})
			require.NoError(t, err)
			s, err := New(db, tc.dialect, fmt.Sprintf("rotation-%d", time.Now().UnixNano()), p)
			require.NoError(t, err)
			require.NoError(t, s.Migrate(ctx))
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, err := db.ExecContext(ctx, s.dialect.Bind(`DELETE FROM hypercube_outbox WHERE scope=?`), s.scope)
				require.NoError(t, err)
			})
			reencryptContract(t, s, db)
		})
	}
}

// TestReencryptGuards prevents accidental writes on invalid, canceled or unreadable input.
func TestReencryptGuards(t *testing.T) {
	s, db := testStore(t)
	for _, batch := range []int{-1, 1001} {
		_, err := s.Reencrypt(t.Context(), ReencryptOptions{BatchSize: batch})
		require.ErrorIs(t, err, ErrInvalidOptions)
	}
	_, err := (*Store)(nil).Reencrypt(t.Context(), ReencryptOptions{})
	require.ErrorIs(t, err, ErrUnavailable)
	put(t, s, db, "corrupt")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = s.Reencrypt(ctx, ReencryptOptions{})
	require.ErrorIs(t, err, context.Canceled)
	_, err = db.ExecContext(t.Context(), `UPDATE hypercube_outbox SET intent=?`, []byte("PRIVATE_CORRUPT"))
	require.NoError(t, err)
	report, err := s.Reencrypt(t.Context(), ReencryptOptions{})
	require.ErrorIs(t, err, payload.ErrInvalidEnvelope)
	require.NotContains(t, err.Error(), "PRIVATE")
	require.Zero(t, report.Updated)
}

// TestReencryptConflict verifies ciphertext and state fencing without overwriting a changed row.
func TestReencryptConflict(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()); require.NoError(t, mock.ExpectationsWereMet()) }()
	old, err := payload.New(payload.Options{ActiveKeyID: "old", Keys: map[string][]byte{"old": make([]byte, 32)}})
	require.NoError(t, err)
	current, err := payload.New(payload.Options{ActiveKeyID: "new", Keys: map[string][]byte{"old": make([]byte, 32), "new": bytes.Repeat([]byte{1}, 32)}})
	require.NoError(t, err)
	s, err := New(db, database.SQLite, "test", current)
	require.NoError(t, err)
	plain, err := json.Marshal(intent{Version: 1, Message: &queue.Message{ID: "one"}})
	require.NoError(t, err)
	cipher, err := old.SealIntent(t.Context(), "test", "one", plain)
	require.NoError(t, err)
	mock.ExpectQuery(`SELECT COALESCE`).WithArgs("test").WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(1))
	mock.ExpectQuery(`SELECT id,message_id,state,intent`).WithArgs("test", int64(0), int64(1), 100).WillReturnRows(sqlmock.NewRows([]string{"id", "message_id", "state", "intent"}).AddRow(1, "one", "pending", cipher))
	mock.ExpectExec(`UPDATE hypercube_outbox SET intent=\? WHERE scope=\? AND id=\? AND state=\? AND intent=\?`).WithArgs(sqlmock.AnyArg(), "test", int64(1), "pending", cipher).WillReturnResult(sqlmock.NewResult(0, 0))
	report, err := s.Reencrypt(t.Context(), ReencryptOptions{})
	require.ErrorIs(t, err, ErrRotationIncomplete)
	require.EqualValues(t, 1, report.Skipped)
	require.Zero(t, report.Updated)
	mock.ExpectClose()
}
