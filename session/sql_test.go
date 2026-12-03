package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-hypercube/go-hypercube/database"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
)

// TestSQLDialects checks placeholders and upsert syntax without external databases.
func TestSQLDialects(t *testing.T) {
	for _, d := range []database.Dialect{database.Postgres, database.MySQL} {
		t.Run(string(d), func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			store, err := NewSQLStore(db, d)
			require.NoError(t, err)
			record := Record{ExpiresAt: time.Now().Add(time.Hour), Values: map[string]string{"v": "stored"}}
			body, err := json.Marshal(record)
			require.NoError(t, err)
			insert := "INSERT INTO hypercube_sessions (session_key,data,expires_at) VALUES ($1,$2,$3) ON CONFLICT (session_key) DO UPDATE SET data=excluded.data, expires_at=excluded.expires_at"
			if d == database.MySQL {
				insert = "INSERT INTO hypercube_sessions (session_key,data,expires_at) VALUES (?,?,?) ON DUPLICATE KEY UPDATE data=VALUES(data), expires_at=VALUES(expires_at)"
			}
			mock.ExpectExec(regexp.QuoteMeta(insert)).WithArgs("key", string(body), record.ExpiresAt.UnixMilli()).WillReturnResult(sqlmock.NewResult(0, 1))
			require.NoError(t, store.Save(t.Context(), "key", record))
			query := "SELECT data FROM hypercube_sessions WHERE session_key = " + d.Placeholder(1) + " AND expires_at > " + d.Placeholder(2)
			mock.ExpectQuery(regexp.QuoteMeta(query)).WithArgs("key", sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"data"}).AddRow(string(body)))
			loaded, err := store.Load(t.Context(), "key")
			require.NoError(t, err)
			require.Equal(t, "stored", loaded.Values["v"])
			mock.ExpectQuery(regexp.QuoteMeta(query)).WithArgs("missing", sqlmock.AnyArg()).WillReturnError(sql.ErrNoRows)
			_, err = store.Load(t.Context(), "missing")
			require.ErrorIs(t, err, ErrNotFound)
			require.NoError(t, mock.ExpectationsWereMet())
			mock.ExpectClose()
		})
	}
}

// TestSQLIntegration exercises the same dedicated databases configured for auth CI.
func TestSQLIntegration(t *testing.T) {
	for _, tc := range []struct {
		dialect     database.Dialect
		driver, env string
	}{
		{database.Postgres, "pgx", "AUTH_TEST_POSTGRES_DSN"}, {database.MySQL, "mysql", "AUTH_TEST_MYSQL_DSN"},
	} {
		t.Run(string(tc.dialect), func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if dsn == "" {
				t.Skip("set dedicated database DSN to run")
			}
			db, err := sql.Open(tc.driver, dsn)
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			store, err := NewSQLStore(db, tc.dialect)
			require.NoError(t, err)
			require.NoError(t, store.EnsureSchema(ctx))
			require.NoError(t, store.EnsureSchema(ctx))
			key, err := (RandomTokens{}).Generate(ctx, time.Time{})
			require.NoError(t, err)
			defer func() {
				cleanup, stop := context.WithTimeout(context.Background(), time.Second)
				defer stop()
				require.NoError(t, store.Delete(cleanup, key))
			}()
			record := Record{ExpiresAt: time.Now().Add(time.Hour), Values: map[string]string{"value": "first"}}
			require.NoError(t, store.Save(ctx, key, record))
			record.Values["value"] = "updated"
			require.NoError(t, store.Save(ctx, key, record))
			loaded, err := store.Load(ctx, key)
			require.NoError(t, err)
			require.Equal(t, "updated", loaded.Values["value"])
			record.ExpiresAt = time.Now().Add(-time.Minute)
			require.NoError(t, store.Save(ctx, key, record))
			_, err = store.Load(ctx, key)
			require.ErrorIs(t, err, ErrNotFound)
		})
	}
}
