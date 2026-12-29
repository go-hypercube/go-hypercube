//go:build cgo

package dbstore

import (
	"database/sql"
	"testing"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/migration"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// sqliteStore opens an in-memory SQLite test store with one connection and
// registers database cleanup with t.
func sqliteStore(t *testing.T) Store {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return Store{DB: db, Dialect: database.SQLite}
}

func TestSQLiteMigrationTransactions(t *testing.T) {
	s := sqliteStore(t)
	ctx := t.Context()
	require.NoError(t, s.EnsureMigrationsTable(ctx))
	assertNumericPrimaryKeys(t, s.DB, s.Dialect, "hypercube_migrations")
	require.NoError(t, s.ApplyMigration(ctx, "owner", "001", []string{"CREATE TABLE users(id INTEGER)"}))
	applied, err := s.IsMigrationApplied(ctx, "owner", "001")
	require.NoError(t, err)
	require.True(t, applied)
	entries, err := s.AppliedMigrations(ctx, nil)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	// The duplicate history INSERT must roll back the preceding DDL.
	require.Error(t, s.ApplyMigration(ctx, "owner", "001", []string{"CREATE TABLE orphan(id INTEGER)"}))
	var count int
	require.NoError(t, s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE name='orphan'").Scan(&count))
	require.Zero(t, count)
	_, err = s.DB.ExecContext(ctx, "CREATE TRIGGER block_history_delete BEFORE DELETE ON hypercube_migrations BEGIN SELECT RAISE(ABORT, 'blocked'); END")
	require.NoError(t, err)
	require.Error(t, s.RevertMigration(ctx, "owner", "001", []string{"DROP TABLE users"}))
	require.NoError(t, s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE name='users'").Scan(&count))
	require.Equal(t, 1, count)
	_, err = s.DB.ExecContext(ctx, "DROP TRIGGER block_history_delete")
	require.NoError(t, err)
	require.NoError(t, s.RevertMigration(ctx, "owner", "001", []string{"DROP TABLE users"}))
	applied, err = s.IsMigrationApplied(ctx, "owner", "001")
	require.NoError(t, err)
	require.False(t, applied)
}

func TestSQLiteMigrationWithBlockComment(t *testing.T) {
	s := sqliteStore(t)
	ctx := t.Context()
	m, err := migration.ParseRawMigration("001", `-- +migrate up
/* path /data/* */ CREATE TABLE t(id INT);
INSERT INTO t VALUES (1);
-- +migrate down
DROP TABLE t;`, s.Dialect)
	require.NoError(t, err)
	require.NoError(t, s.EnsureMigrationsTable(ctx))
	require.NoError(t, s.ApplyMigration(ctx, "owner", m.Name(), m.Up))
	var id int
	require.NoError(t, s.DB.QueryRowContext(ctx, "SELECT id FROM t").Scan(&id))
	require.Equal(t, 1, id)
	require.NoError(t, s.RevertMigration(ctx, "owner", m.Name(), m.Down))
}

func TestSQLiteSeederReplacementPreservesPreviousSuccess(t *testing.T) {
	s := sqliteStore(t)
	ctx := t.Context()
	require.NoError(t, s.EnsureSeedersTable(ctx))
	assertNumericPrimaryKeys(t, s.DB, s.Dialect, "hypercube_seeders", "hypercube_seeder_claims")
	require.NoError(t, s.RecordSeederRun(ctx, "owner", "seed"))
	var rowID int64
	require.NoError(t, s.DB.QueryRowContext(ctx, "SELECT id FROM hypercube_seeders WHERE namespace='owner' AND name='seed'").Scan(&rowID))
	before, err := s.SeederRunTimes(ctx, "owner")
	require.NoError(t, err)
	_, err = s.DB.ExecContext(ctx, "CREATE TRIGGER block_seed_insert BEFORE INSERT ON hypercube_seeders BEGIN SELECT RAISE(ABORT, 'blocked'); END")
	require.NoError(t, err)
	require.Error(t, s.ReplaceSeederRunRecord(ctx, "owner", "seed"))
	after, err := s.SeederRunTimes(ctx, "owner")
	require.NoError(t, err)
	require.Equal(t, before, after)
	_, err = s.DB.ExecContext(ctx, "DROP TRIGGER block_seed_insert")
	require.NoError(t, err)
	require.NoError(t, s.ReplaceSeederRunRecord(ctx, "owner", "seed"))
	ran, err := s.HasSeederRunRecord(ctx, "owner", "seed")
	require.NoError(t, err)
	require.True(t, ran)
	var retainedID int64
	require.NoError(t, s.DB.QueryRowContext(ctx, "SELECT id FROM hypercube_seeders WHERE namespace='owner' AND name='seed'").Scan(&retainedID))
	require.Equal(t, rowID, retainedID)
}
