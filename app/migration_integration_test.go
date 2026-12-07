//go:build cgo

package app

import (
	"database/sql"
	"testing"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/migration"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

func TestSQLiteMigrationRollbackHistory(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.ExecContext(t.Context(), "PRAGMA query_only = ON")
	require.NoError(t, err)
	reader := &App{database: db, dialect: database.SQLite}
	entries, err := reader.AppliedMigrations(t.Context())
	require.NoError(t, err)
	require.Empty(t, entries)
	_, err = db.ExecContext(t.Context(), "PRAGMA query_only = OFF")
	require.NoError(t, err)
	testMigrationRollbackHistory(t, db, database.SQLite)
}

func TestSQLiteMigrationStateReadOnly(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	a := &App{database: db, dialect: database.SQLite}
	require.NoError(t, a.RegisterMigration(
		&migration.Migration{MigrationName: "001", Up: []string{"SELECT 1"}},
		&migration.Migration{MigrationName: "002", Up: []string{"SELECT 2"}},
	))
	require.NoError(t, a.Setup(t.Context()))
	_, err = db.ExecContext(t.Context(), "PRAGMA query_only = ON")
	require.NoError(t, err)
	states, err := a.MigrationState(t.Context())
	require.NoError(t, err)
	require.Len(t, states, 1)
	require.Equal(t, 2, states[0].Pending)
	require.Empty(t, states[0].Current)
	var count int
	require.NoError(t, db.QueryRowContext(t.Context(),
		"SELECT COUNT(*) FROM sqlite_master WHERE name = 'hypercube_migrations'").Scan(&count))
	require.Zero(t, count)

	_, err = db.ExecContext(t.Context(), "PRAGMA query_only = OFF")
	require.NoError(t, err)
	require.NoError(t, a.RunMigrationsUpTo(t.Context(), hostAppNamespace, "001"))
	_, err = db.ExecContext(t.Context(), "PRAGMA query_only = ON")
	require.NoError(t, err)
	states, err = a.MigrationState(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, states[0].Pending)
	require.Equal(t, "001", states[0].Current)
	require.True(t, states[0].Statuses[0].Applied)
	require.NotNil(t, states[0].Statuses[0].AppliedAt)
}
