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
	"github.com/go-hypercube/go-hypercube/database/sqltime"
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
			record := Record{ExpiresAt: time.Date(2030, 1, 1, 12, 0, 0, 123456000, time.UTC), Values: map[string]string{"v": "stored"}}
			body, err := json.Marshal(record)
			require.NoError(t, err)
			insert := "INSERT INTO hypercube_sessions (session_key,data,expires_at) VALUES ($1,$2,$3) ON CONFLICT (session_key) DO UPDATE SET data=excluded.data, expires_at=excluded.expires_at"
			if d == database.MySQL {
				insert = "INSERT INTO hypercube_sessions (session_key,data,expires_at) VALUES (?,?,?) AS incoming ON DUPLICATE KEY UPDATE data=incoming.data, expires_at=incoming.expires_at"
			}
			mock.ExpectExec(regexp.QuoteMeta(insert)).WithArgs("key", string(body), sqltime.Value(d, record.ExpiresAt)).WillReturnResult(sqlmock.NewResult(0, 1))
			require.NoError(t, store.Save(t.Context(), "key", record))
			query := "SELECT data,expires_at FROM hypercube_sessions WHERE session_key = " + d.Placeholder(1) + " AND expires_at > " + d.Placeholder(2)
			mock.ExpectQuery(regexp.QuoteMeta(query)).WithArgs("key", sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"data", "expires_at"}).AddRow(string(body), record.ExpiresAt))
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
		{database.Postgres, "pgx", "POSTGRES_DSN"}, {database.MySQL, "mysql", "MYSQL_DSN"},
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
			assertNumericPrimaryKeys(t, db, tc.dialect, "hypercube_sessions")
			require.NoError(t, store.EnsureSchema(ctx))
			t.Run("storage", func(t *testing.T) { exerciseSQLSessionStore(t, store) })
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

// TestSQLSQLite checks the SQL store contract without an external database.
func TestSQLSQLite(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	store, err := NewSQLStore(db, database.SQLite)
	require.NoError(t, err)
	require.NoError(t, store.EnsureSchema(t.Context()))
	assertNumericPrimaryKeys(t, db, database.SQLite, "hypercube_sessions")
	require.NoError(t, store.EnsureSchema(t.Context()))
	exerciseSQLSessionStore(t, store)
	// SQLite must reject malformed JSON instead of storing an unreadable session.
	_, err = db.ExecContext(t.Context(), "INSERT INTO hypercube_sessions (session_key,data,expires_at) VALUES (?,?,?)", "bad-json", "invalid", sqltime.Value(database.SQLite, time.Now()))
	require.Error(t, err)
}

// exerciseSQLSessionStore checks expiry, JSON, native types, and key semantics on each backend.
func exerciseSQLSessionStore(t *testing.T, store *SQLStore) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	now := time.Date(2030, 1, 2, 0, 4, 5, 0, time.UTC)
	previousClock := store.clock
	store.clock = func() time.Time { return now }
	defer func() { store.clock = previousClock }()
	prefix, err := (RandomTokens{}).Generate(ctx, time.Time{})
	require.NoError(t, err)
	keys := []string{prefix + ":Case", prefix + ":case", prefix + ":before", prefix + ":equal", prefix + ":after"}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, key := range keys {
			require.NoError(t, store.Delete(cleanup, key))
		}
	})
	input := time.Date(2030, 1, 2, 3, 4, 5, 123456789, time.FixedZone("offset", 3*3600))
	normalized := time.Date(2030, 1, 2, 0, 4, 5, 123456000, time.UTC)
	record := Record{ExpiresAt: input, Values: map[string]string{"unicode": "مرحبا", "empty": ""}, Flash: map[string]string{"notice": "one load"}}
	require.NoError(t, store.Save(ctx, keys[0], record))
	require.Equal(t, input, record.ExpiresAt, "Save must not modify the caller's record")
	loaded, err := store.Load(ctx, keys[0])
	require.NoError(t, err)
	require.Equal(t, normalized, loaded.ExpiresAt)
	require.Equal(t, record.Values, loaded.Values)
	require.Equal(t, record.Flash, loaded.Flash)
	var body string
	var columnTime time.Time
	query := "SELECT data,expires_at FROM hypercube_sessions WHERE session_key=" + store.Dialect.Placeholder(1)
	require.NoError(t, store.DB.QueryRowContext(ctx, query, keys[0]).Scan(&body, sqltime.Scan(&columnTime)))
	var encoded Record
	require.NoError(t, json.Unmarshal([]byte(body), &encoded))
	require.Equal(t, columnTime, encoded.ExpiresAt)
	record.Values["unicode"] = "updated"
	require.NoError(t, store.Save(ctx, keys[0], record))
	require.NoError(t, store.Save(ctx, keys[1], Record{ExpiresAt: input, Values: map[string]string{"separate": "key"}}))
	loaded, err = store.Load(ctx, keys[0])
	require.NoError(t, err)
	require.Equal(t, "updated", loaded.Values["unicode"])
	loaded, err = store.Load(ctx, keys[1])
	require.NoError(t, err)
	require.Equal(t, "key", loaded.Values["separate"])
	// SQL expiry remains authoritative even if stored JSON contains an older deadline.
	authoritative := normalized.Add(time.Second)
	update := "UPDATE hypercube_sessions SET expires_at=" + store.Dialect.Placeholder(1) + " WHERE session_key=" + store.Dialect.Placeholder(2)
	_, err = store.DB.ExecContext(ctx, update, sqltime.Value(store.Dialect, authoritative), keys[0])
	require.NoError(t, err)
	loaded, err = store.Load(ctx, keys[0])
	require.NoError(t, err)
	require.Equal(t, authoritative, loaded.ExpiresAt)
	for i, key := range keys[2:] {
		require.NoError(t, store.Save(ctx, key, Record{ExpiresAt: now.Add(time.Duration(i-1) * time.Microsecond), Values: map[string]string{}}))
		_, err = store.Load(ctx, key)
		if i < 2 {
			require.ErrorIs(t, err, ErrNotFound)
		} else {
			require.NoError(t, err)
		}
	}
	require.NoError(t, store.PruneExpired(ctx))
	for i, key := range keys[2:] {
		var count int
		require.NoError(t, store.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM hypercube_sessions WHERE session_key="+store.Dialect.Placeholder(1), key).Scan(&count))
		if i < 2 {
			require.Zero(t, count)
		} else {
			require.Equal(t, 1, count)
		}
	}
	require.NoError(t, store.Delete(ctx, keys[0]))
	require.NoError(t, store.Delete(ctx, keys[0]))
	_, err = store.Load(ctx, keys[0])
	require.ErrorIs(t, err, ErrNotFound)
	for _, tc := range []struct{ column, postgres, mysql, sqlite string }{
		{"data", "jsonb", "json", "TEXT"},
		{"expires_at", "timestamptz", "datetime", "TEXT"},
	} {
		var actual string
		switch store.Dialect {
		case database.Postgres:
			require.NoError(t, store.DB.QueryRowContext(ctx, "SELECT udt_name FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='hypercube_sessions' AND column_name=$1", tc.column).Scan(&actual))
			require.Equal(t, tc.postgres, actual)
		case database.MySQL:
			require.NoError(t, store.DB.QueryRowContext(ctx, "SELECT data_type FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='hypercube_sessions' AND column_name=?", tc.column).Scan(&actual))
			require.Equal(t, tc.mysql, actual)
		case database.SQLite:
			require.NoError(t, store.DB.QueryRowContext(ctx, "SELECT type FROM pragma_table_info('hypercube_sessions') WHERE name=?", tc.column).Scan(&actual))
			require.Equal(t, tc.sqlite, actual)
		}
	}
}
