package app

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/go-hypercube/go-hypercube/app/testdata/mysqlmigration"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/internal/dbstore"
	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---- registration ----

func TestRegisterMigration(t *testing.T) {
	app, _ := newMockApp(t, "")

	m1 := &migration.Migration{MigrationName: "0001_a", Up: []string{"up1"}, Down: []string{"down1"}}
	m2 := &migration.Migration{MigrationName: "0002_b", Up: []string{"up2"}, Down: []string{"down2"}}

	err := app.RegisterMigration(m1, m2)
	require.NoError(t, err)

	got := app.Migrations()
	require.Len(t, got, 2)
	assert.Equal(t, hostAppNamespace, got[0].Namespace)
	assert.Equal(t, "0001_a", got[0].Item.MigrationName)
	assert.Equal(t, hostAppNamespace, got[1].Namespace)
	assert.Equal(t, "0002_b", got[1].Item.MigrationName)
}

func TestRegisterMigrationFromFsUsesDatabaseDialect(t *testing.T) {
	app, _ := newMockApp(t, "mysql")
	require.NoError(t, app.RegisterMigrationFromFs(mysqlmigration.Files))

	migrations := app.Migrations()
	require.Len(t, migrations, 1)
	require.Equal(t, []string{`INSERT INTO messages(body) VALUES ('it\'s fine');`}, migrations[0].Item.Up)
	require.Equal(t, []string{"DELETE FROM messages;"}, migrations[0].Item.Down)
}

func TestRegisterMigrationForNamespace_Appends(t *testing.T) {
	app, _ := newMockApp(t, "")

	require.NoError(t, app.registerMigrationForNamespace("pluginA",
		&migration.Migration{MigrationName: "0001"}))
	require.NoError(t, app.registerMigrationForNamespace("pluginB",
		&migration.Migration{MigrationName: "0001"}))

	got := app.Migrations()
	require.Len(t, got, 2)
	assert.Equal(t, "pluginA", got[0].Namespace)
	assert.Equal(t, "pluginB", got[1].Namespace)
}

// ---- indexOfMigration ----

func TestIndexOfMigration(t *testing.T) {
	ordered := []*migration.Migration{
		{MigrationName: "0001"},
		{MigrationName: "0002"},
		{MigrationName: "0003"},
	}

	assert.Equal(t, 0, indexOfMigration(ordered, "0001"))
	assert.Equal(t, 2, indexOfMigration(ordered, "0003"))
	assert.Equal(t, -1, indexOfMigration(ordered, "does-not-exist"))
	assert.Equal(t, -1, indexOfMigration(nil, "0001"))
}

// ---- ensureMigrationsTable ----

func TestEnsureMigrationsTable(t *testing.T) {
	app, mock := newMockApp(t, "")

	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
		WillReturnResult(sqlmock.NewResult(0, 0))

	err := app.ensureMigrationsTable(t.Context())
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func expectPostgresMigrationTable(mock sqlmock.Sqlmock) {
	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations \( id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY, namespace TEXT NOT NULL, name TEXT NOT NULL,`).
		WillReturnResult(sqlmock.NewResult(0, 0))
}

func TestPostgresMigrationKeys(t *testing.T) {
	app, mock := newMockApp(t, "postgres")
	expectPostgresMigrationTable(mock)
	require.NoError(t, app.ensureMigrationsTable(t.Context()))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMySQLMigrationKeys(t *testing.T) {
	app, mock := newMockApp(t, "mysql")
	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations \( id BIGINT AUTO_INCREMENT PRIMARY KEY, namespace VARBINARY\(764\) NOT NULL, name VARBINARY\(764\) NOT NULL,`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	require.NoError(t, app.ensureMigrationsTable(t.Context()))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMigrationHistoryKeyLimits(t *testing.T) {
	app, mock := newMockApp(t, "mysql")
	atLimit := strings.Repeat("🌍", 191)
	m := &migration.Migration{MigrationName: atLimit}
	require.NoError(t, app.registerMigrationForNamespace(atLimit, m))
	tooLong := atLimit + "x"
	err := app.registerMigrationForNamespace("new", m, &migration.Migration{MigrationName: tooLong})
	require.ErrorContains(t, err, "764 bytes")
	require.ErrorContains(t, app.registerMigrationForNamespace(tooLong, m), "764 bytes")
	require.Len(t, app.Migrations(), 1)
	// The store must also reject the key before opening a transaction or executing DDL.
	err = app.dbStore().ApplyMigration(t.Context(), "owner", tooLong, []string{"CREATE TABLE t(id INT)"})
	require.ErrorContains(t, err, "764 bytes")
	require.NoError(t, mock.ExpectationsWereMet())

	pg, _ := newMockApp(t, "postgres")
	require.NoError(t, pg.registerMigrationForNamespace(tooLong, &migration.Migration{MigrationName: tooLong}))
}

func TestEnsureMigrationsTable_Error(t *testing.T) {
	app, mock := newMockApp(t, "")

	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
		WillReturnError(assert.AnError)

	err := app.ensureMigrationsTable(t.Context())
	assert.ErrorIs(t, err, assert.AnError)
	require.NoError(t, mock.ExpectationsWereMet())
}

// ---- isMigrationApplied (dialect-sensitive) ----

func TestIsMigrationApplied(t *testing.T) {
	t.Run("true, unknown dialect uses ? placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM hypercube_migrations WHERE namespace = \? AND name = \?\)`).
			WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

		applied, err := app.isMigrationApplied(t.Context(), "auth", "0001")
		require.NoError(t, err)
		assert.True(t, applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("false", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM hypercube_migrations WHERE namespace = \? AND name = \?\)`).
			WithArgs("auth", "0002").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

		applied, err := app.isMigrationApplied(t.Context(), "auth", "0002")
		require.NoError(t, err)
		assert.False(t, applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("postgres dialect uses $1 $2 placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "postgres")
		mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM hypercube_migrations WHERE namespace = \$1 AND name = \$2\)`).
			WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

		applied, err := app.isMigrationApplied(t.Context(), "auth", "0001")
		require.NoError(t, err)
		assert.True(t, applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("query error propagates", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		mock.ExpectQuery(`SELECT EXISTS`).
			WillReturnError(assert.AnError)

		_, err := app.isMigrationApplied(t.Context(), "auth", "0001")
		assert.ErrorIs(t, err, assert.AnError)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// Migration history writes use driver-specific placeholders.

func TestRecordAppliedMigration(t *testing.T) {
	t.Run("unknown dialect uses ? placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectExec(`INSERT INTO hypercube_migrations \(namespace, name\) VALUES \(\?, \?\)`).
			WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := app.recordAppliedMigration(t.Context(), "auth", "0001")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("postgres dialect uses $1 $2 placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "postgres")

		mock.ExpectExec(`INSERT INTO hypercube_migrations \(namespace, name\) VALUES \(\$1, \$2\)`).
			WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := app.recordAppliedMigration(t.Context(), "auth", "0001")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("mysql dialect uses ? placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "mysql")

		mock.ExpectExec(`INSERT INTO hypercube_migrations \(namespace, name\) VALUES \(\?, \?\)`).
			WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := app.recordAppliedMigration(t.Context(), "auth", "0001")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestRecordAppliedMigration_Error(t *testing.T) {
	app, mock := newMockApp(t, "")

	mock.ExpectExec(`INSERT INTO hypercube_migrations`).
		WillReturnError(assert.AnError)

	err := app.recordAppliedMigration(t.Context(), "auth", "0001")
	assert.ErrorIs(t, err, assert.AnError)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDeleteAppliedMigrationRecord(t *testing.T) {
	t.Run("unknown dialect uses ? placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectExec(`DELETE FROM hypercube_migrations WHERE namespace = \? AND name = \?`).
			WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := app.deleteAppliedMigrationRecord(t.Context(), "auth", "0001")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("postgres dialect uses $1 $2 placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "postgres")

		mock.ExpectExec(`DELETE FROM hypercube_migrations WHERE namespace = \$1 AND name = \$2`).
			WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := app.deleteAppliedMigrationRecord(t.Context(), "auth", "0001")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestDeleteAppliedMigrationRecord_Error(t *testing.T) {
	app, mock := newMockApp(t, "")

	mock.ExpectExec(`DELETE FROM hypercube_migrations`).
		WillReturnError(assert.AnError)

	err := app.deleteAppliedMigrationRecord(t.Context(), "auth", "0001")
	assert.ErrorIs(t, err, assert.AnError)
	require.NoError(t, mock.ExpectationsWereMet())
}

// ---- executeSQLStatements ----

func TestExecuteSQLStatements(t *testing.T) {
	t.Run("all succeed, run in order", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectBegin()
		mock.ExpectExec(`create table a`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`create table b`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectCommit()

		tx, err := app.database.Begin()
		require.NoError(t, err)

		err = dbstore.ExecuteSQLStatements(t.Context(), tx, []string{"create table a", "create table b"})
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("stops at first failing statement", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectBegin()
		mock.ExpectExec(`create table a`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`bad sql`).WillReturnError(assert.AnError)
		mock.ExpectRollback()

		tx, err := app.database.Begin()
		require.NoError(t, err)

		err = dbstore.ExecuteSQLStatements(t.Context(), tx, []string{"create table a", "bad sql", "never runs"})
		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		require.NoError(t, tx.Rollback())
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- RunMigrationsUpTo ----

func TestRunMigrationsUpTo(t *testing.T) {
	t.Run("applies not-yet-applied migrations up to and including target", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001", Up: []string{"create table a"}},
			&migration.Migration{MigrationName: "0002", Up: []string{"create table b"}},
			&migration.Migration{MigrationName: "0003", Up: []string{"create table c"}}, // beyond target, must not run
		))

		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		// 0001: not applied -> runs
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectBegin()
		mock.ExpectExec(`create table a`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`INSERT INTO hypercube_migrations`).WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		mock.ExpectCommit()

		// 0002: already applied -> skipped entirely
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0002").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

		// 0003 must never be queried/run since target is "0002"

		err := app.RunMigrationsUpTo(t.Context(), "auth", "0002")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("target not found in namespace", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001"}))

		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		err := app.RunMigrationsUpTo(t.Context(), "auth", "does-not-exist")
		require.Error(t, err)
		assert.Contains(t, err.Error(), `migration "does-not-exist" not found in namespace "auth"`)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("stops and returns error when an Up statement fails, later migrations not attempted", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001", Up: []string{"bad sql"}},
			&migration.Migration{MigrationName: "0002", Up: []string{"create table b"}},
		))

		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectBegin()
		mock.ExpectExec(`bad sql`).WillReturnError(assert.AnError)
		mock.ExpectRollback()

		err := app.RunMigrationsUpTo(t.Context(), "auth", "0002")
		require.Error(t, err)
		assert.Contains(t, err.Error(), `apply "auth"/"0001"`)
		require.NoError(t, mock.ExpectationsWereMet()) // 0002 was never touched
	})

	t.Run("ensureMigrationsTable failure short-circuits", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnError(assert.AnError)

		err := app.RunMigrationsUpTo(t.Context(), "auth", "0001")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ensure migrations table")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- RunMigrationsDownTo ----

func migrationHistoryRows(keys ...[2]string) *sqlmock.Rows {
	rows := sqlmock.NewRows([]string{"namespace", "name", "applied_at"})
	for _, key := range keys {
		rows.AddRow(key[0], key[1], time.Unix(0, 0))
	}
	return rows
}

func TestRunMigrationsDownTo(t *testing.T) {
	t.Run("reverts newest-first down to but not including target", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001", Down: []string{"drop table a"}}, // at/before target: untouched
			&migration.Migration{MigrationName: "0002", Down: []string{"drop table b"}}, // reverted
			&migration.Migration{MigrationName: "0003", Down: []string{"drop table c"}}, // reverted first
		))

		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		mock.ExpectQuery("SELECT namespace, name, applied_at").WithArgs("auth").
			WillReturnRows(migrationHistoryRows([2]string{"auth", "0002"}, [2]string{"auth", "0001"}, [2]string{"auth", "0003"}))
		// 0003 reverted first (descending order)
		mock.ExpectBegin()
		mock.ExpectExec(`drop table c`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`DELETE FROM hypercube_migrations`).WithArgs("auth", "0003").
			WillReturnResult(sqlmock.NewResult(0, 1))

		mock.ExpectCommit()

		// 0002 reverted next
		mock.ExpectBegin()
		mock.ExpectExec(`drop table b`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`DELETE FROM hypercube_migrations`).WithArgs("auth", "0002").
			WillReturnResult(sqlmock.NewResult(0, 1))

		mock.ExpectCommit()

		// 0001 is the target itself -> never touched

		err := app.RunMigrationsDownTo(t.Context(), "auth", "0001")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("empty target reverts everything applied", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{
				MigrationName: "0001",
				Down:          []string{"drop table a"},
			},
			&migration.Migration{
				MigrationName: "0002",
				Down:          []string{"drop table b"},
			},
		))

		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		mock.ExpectQuery("SELECT namespace, name, applied_at").WithArgs("auth").
			WillReturnRows(migrationHistoryRows([2]string{"auth", "0001"}, [2]string{"auth", "0002"}))
		// Latest migration is reverted first.
		mock.ExpectBegin()
		mock.ExpectExec(`drop table b`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		mock.ExpectExec(`DELETE FROM hypercube_migrations`).
			WithArgs("auth", "0002").
			WillReturnResult(sqlmock.NewResult(0, 1))

		mock.ExpectCommit()

		mock.ExpectBegin()
		mock.ExpectExec(`drop table a`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		mock.ExpectExec(`DELETE FROM hypercube_migrations`).
			WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(0, 1))

		mock.ExpectCommit()

		err := app.RunMigrationsDownTo(t.Context(), "auth", "")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("never-applied migrations are skipped without reverting", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001", Down: []string{"drop table a"}},
		))

		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery("SELECT namespace, name, applied_at").WithArgs("auth").
			WillReturnRows(migrationHistoryRows())
		// no Begin/Exec/Commit/DELETE expected

		err := app.RunMigrationsDownTo(t.Context(), "auth", "")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("target not found in namespace", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001"}))

		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		err := app.RunMigrationsDownTo(t.Context(), "auth", "does-not-exist")
		require.Error(t, err)
		assert.Contains(t, err.Error(), `migration "does-not-exist" not found in namespace "auth"`)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- migrateNamespaceUpToLatest ----

func TestMigrateNamespaceUpToLatest(t *testing.T) {
	t.Run("no-op when namespace has no migrations", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		// no expectations set at all — function must return before touching the DB
		err := app.migrateNamespaceUpToLatest(t.Context(), "empty-namespace")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("migrates up to the newest registered migration", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001", Up: []string{"create table a"}},
			&migration.Migration{MigrationName: "0002", Up: []string{"create table b"}},
		))

		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0002").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

		err := app.migrateNamespaceUpToLatest(t.Context(), "auth")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- MigrateAllUp ----

func TestMigrateAllUp(t *testing.T) {
	t.Run("errors if Setup has not been called", func(t *testing.T) {
		app := &App{phase: phaseNew}
		err := app.MigrateAllUp(t.Context())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "did you forget to call Setup()")
	})

	t.Run("migrates plugin namespaces first in plugin order, then remaining namespaces", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		app.phase = phaseSetup
		app.plugins = []plugin.Plugin{
			&fakePlugin{name: "pluginB"},
			&fakePlugin{name: "pluginA"}, // deliberately not alpha order: this order must be honored, not re-sorted
		}

		require.NoError(t, app.registerMigrationForNamespace("pluginB",
			&migration.Migration{MigrationName: "0001", Up: []string{"create table pb"}}))
		require.NoError(t, app.registerMigrationForNamespace("pluginA",
			&migration.Migration{MigrationName: "0001", Up: []string{"create table pa"}}))
		require.NoError(t, app.registerMigrationForNamespace(hostAppNamespace,
			&migration.Migration{MigrationName: "0001", Up: []string{"create table dev"}}))

		// pluginB migrated first
		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("pluginB", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectBegin()
		mock.ExpectExec(`create table pb`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`INSERT INTO hypercube_migrations`).WithArgs("pluginB", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		mock.ExpectCommit()

		// pluginA migrated second
		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("pluginA", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectBegin()
		mock.ExpectExec(`create table pa`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`INSERT INTO hypercube_migrations`).WithArgs("pluginA", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		mock.ExpectCommit()

		// frameworkDevNamespace ("owner") migrated last, since it's not a
		// currently-registered plugin
		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs(hostAppNamespace, "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectBegin()
		mock.ExpectExec(`create table dev`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`INSERT INTO hypercube_migrations`).WithArgs(hostAppNamespace, "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		mock.ExpectCommit()

		err := app.MigrateAllUp(t.Context())
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("stops at first namespace that fails", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		app.phase = phaseSetup
		app.plugins = []plugin.Plugin{&fakePlugin{name: "pluginA"}}

		require.NoError(t, app.registerMigrationForNamespace("pluginA",
			&migration.Migration{MigrationName: "0001", Up: []string{"bad sql"}}))
		require.NoError(t, app.registerMigrationForNamespace(hostAppNamespace,
			&migration.Migration{MigrationName: "0001", Up: []string{"create table dev"}}))

		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("pluginA", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectBegin()
		mock.ExpectExec(`bad sql`).WillReturnError(assert.AnError)
		mock.ExpectRollback()

		err := app.MigrateAllUp(t.Context())
		require.Error(t, err)
		// frameworkDevNamespace must never be reached
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- orderedMigrationNamespaces ----

func TestOrderedMigrationNamespaces(t *testing.T) {
	t.Run("plugins first in dependency order, then remaining sorted", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		app.plugins = []plugin.Plugin{
			&fakePlugin{name: "pluginB"},
			&fakePlugin{name: "pluginA"}, // deliberately not alpha: order must be preserved
		}

		require.NoError(t, app.registerMigrationForNamespace("pluginB", &migration.Migration{MigrationName: "0001"}))
		require.NoError(t, app.registerMigrationForNamespace("pluginA", &migration.Migration{MigrationName: "0001"}))
		require.NoError(t, app.registerMigrationForNamespace(hostAppNamespace, &migration.Migration{MigrationName: "0001"}))
		require.NoError(t, app.registerMigrationForNamespace("zzz-no-plugin", &migration.Migration{MigrationName: "0001"}))

		got := app.orderedMigrationNamespaces()
		// pluginB, pluginA (plugin order preserved) then sorted remainder:
		// frameworkDevNamespace = "owner", "zzz-no-plugin"
		assert.Equal(t, []string{"pluginB", "pluginA", hostAppNamespace, "zzz-no-plugin"}, got)
	})

	t.Run("plugin with no registered migrations is skipped", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		app.plugins = []plugin.Plugin{
			&fakePlugin{name: "pluginA"}, // has no migrations registered
		}
		require.NoError(t, app.registerMigrationForNamespace(hostAppNamespace, &migration.Migration{MigrationName: "0001"}))

		got := app.orderedMigrationNamespaces()
		assert.Equal(t, []string{hostAppNamespace}, got)
	})

	t.Run("no plugins, only sorted remainder", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("billing", &migration.Migration{MigrationName: "0001"}))
		require.NoError(t, app.registerMigrationForNamespace("auth", &migration.Migration{MigrationName: "0001"}))

		got := app.orderedMigrationNamespaces()
		assert.Equal(t, []string{"auth", "billing"}, got)
	})

	t.Run("no migrations registered at all", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		app.plugins = []plugin.Plugin{&fakePlugin{name: "pluginA"}}

		got := app.orderedMigrationNamespaces()
		assert.Empty(t, got)
	})
}

// ---- appliedTimes ----

func TestAppliedTimes(t *testing.T) {
	t.Run("returns name -> applied_at map, unknown dialect uses ? placeholder", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \? ORDER BY applied_at DESC, name DESC`).
			WithArgs("auth").
			WillReturnRows(
				sqlmock.NewRows([]string{"namespace", "name", "applied_at"}).
					AddRow("auth", "0001", t1).
					AddRow("auth", "0002", t2),
			)

		got, err := app.appliedMigrations(t.Context(), "auth")
		require.NoError(t, err)
		assert.True(t, assert.ObjectsAreEqualValues(
			dbstore.MigrationEntry{
				Namespace: "auth",
				Name:      "0001",
				AppliedAt: t1,
			},
			*got[0],
		))
		assert.True(t, assert.ObjectsAreEqualValues(
			dbstore.MigrationEntry{
				Namespace: "auth",
				Name:      "0002",
				AppliedAt: t2,
			},
			*got[1],
		))

		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("postgres dialect uses $1 placeholder", func(t *testing.T) {
		app, mock := newMockApp(t, "postgres")

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \$1 ORDER BY applied_at DESC, name DESC`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "applied_at"}))

		got, err := app.appliedMigrations(t.Context(), "auth")
		require.NoError(t, err)
		assert.Empty(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("empty result set", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \? ORDER BY applied_at DESC, name DESC`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "applied_at"}))

		got, err := app.appliedMigrations(t.Context(), "auth")
		require.NoError(t, err)
		assert.Empty(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("query error propagates", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \? ORDER BY applied_at DESC, name DESC`).
			WillReturnError(assert.AnError)

		_, err := app.appliedMigrations(t.Context(), "auth")
		assert.ErrorIs(t, err, assert.AnError)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("row scan error propagates", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \?`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "applied_at"}).
				AddRow("auth", "0001", "not-a-time")) // wrong type triggers Scan error

		_, err := app.appliedMigrations(t.Context(), "auth")
		require.Error(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- namespaceMigrationState ----

func TestNamespaceMigrationState(t *testing.T) {
	t.Run("mix of applied and pending, Current is highest applied Name", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001"},
			&migration.Migration{MigrationName: "0002"},
			&migration.Migration{MigrationName: "0003"},
		))

		t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \? ORDER BY applied_at DESC, name DESC`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "applied_at"}).
				AddRow("auth", "0001", t1).
				AddRow("auth", "0002", t2))
			// 0003 not applied

		state, err := app.namespaceMigrationState(t.Context(), "auth")
		require.NoError(t, err)

		assert.Equal(t, "auth", state.Namespace)
		assert.Equal(t, "0002", state.Current)
		assert.Equal(t, 1, state.Pending)
		require.Len(t, state.Statuses, 3)

		assert.Equal(t, MigrationStatus{Namespace: "auth", Name: "0001", Applied: true, AppliedAt: &t1}, state.Statuses[0])
		assert.Equal(t, MigrationStatus{Namespace: "auth", Name: "0002", Applied: true, AppliedAt: &t2}, state.Statuses[1])
		assert.Equal(t, MigrationStatus{Namespace: "auth", Name: "0003", Applied: false, AppliedAt: nil}, state.Statuses[2])

		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("nothing applied", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001"},
		))

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \? ORDER BY applied_at DESC, name DESC`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "applied_at"}))

		state, err := app.namespaceMigrationState(t.Context(), "auth")
		require.NoError(t, err)
		assert.Equal(t, "", state.Current)
		assert.Equal(t, 1, state.Pending)
		assert.False(t, state.Statuses[0].Applied)
		assert.Nil(t, state.Statuses[0].AppliedAt)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("everything applied", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001"},
			&migration.Migration{MigrationName: "0002"},
		))

		t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \? ORDER BY applied_at DESC, name DESC`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "applied_at"}).
				AddRow("auth", "0001", t1).
				AddRow("auth", "0002", t2))

		state, err := app.namespaceMigrationState(t.Context(), "auth")
		require.NoError(t, err)
		assert.Equal(t, "0002", state.Current)
		assert.Equal(t, 0, state.Pending)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("namespace with no registered migrations", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \? ORDER BY applied_at DESC, name DESC`).
			WithArgs("empty-namespace").
			WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "applied_at"}))

		state, err := app.namespaceMigrationState(t.Context(), "empty-namespace")
		require.NoError(t, err)
		assert.Equal(t, "empty-namespace", state.Namespace)
		assert.Equal(t, "", state.Current)
		assert.Equal(t, 0, state.Pending)
		assert.Empty(t, state.Statuses)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("appliedTimes error propagates", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth", &migration.Migration{MigrationName: "0001"}))

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \? ORDER BY applied_at DESC, name DESC`).
			WillReturnError(assert.AnError)

		_, err := app.namespaceMigrationState(t.Context(), "auth")
		assert.ErrorIs(t, err, assert.AnError)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- MigrationState ----

func TestMigrationState(t *testing.T) {
	t.Run("missing history returns pending without creating a table", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.RegisterMigration(&migration.Migration{MigrationName: "001"}))
		app.phase = phaseSetup

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations`).
			WithArgs(hostAppNamespace).
			WillReturnError(errors.New("no such table: hypercube_migrations"))

		states, err := app.MigrationState(t.Context())
		require.NoError(t, err)
		require.Len(t, states, 1)
		require.Equal(t, 1, states[0].Pending)
		require.False(t, states[0].Statuses[0].Applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("no namespaces registered returns empty slice, no error", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		app.phase = phaseSetup

		got, err := app.MigrationState(t.Context())
		require.NoError(t, err)
		assert.Empty(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("aggregates state across multiple namespaces in plugin-first order", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		app.phase = phaseSetup
		app.plugins = []plugin.Plugin{&fakePlugin{name: "pluginA"}}

		require.NoError(t, app.registerMigrationForNamespace("pluginA",
			&migration.Migration{MigrationName: "0001"},
			&migration.Migration{MigrationName: "0002"},
		))
		require.NoError(t, app.registerMigrationForNamespace(hostAppNamespace,
			&migration.Migration{MigrationName: "0001"},
		))

		t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

		// pluginA queried first
		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \? ORDER BY applied_at DESC, name DESC`).
			WithArgs("pluginA").
			WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "applied_at"}).
				AddRow("pluginA", "0001", t1))

		// frameworkDevNamespace queried second
		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations WHERE namespace = \? ORDER BY applied_at DESC, name DESC`).
			WithArgs(hostAppNamespace).
			WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "applied_at"}))

		got, err := app.MigrationState(t.Context())
		require.NoError(t, err)
		require.Len(t, got, 2)

		assert.Equal(t, "pluginA", got[0].Namespace)
		assert.Equal(t, "0001", got[0].Current)
		assert.Equal(t, 1, got[0].Pending)

		assert.Equal(t, hostAppNamespace, got[1].Namespace)
		assert.Equal(t, "", got[1].Current)
		assert.Equal(t, 1, got[1].Pending)

		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("per-namespace query error is wrapped with namespace context", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		app.phase = phaseSetup
		require.NoError(t, app.registerMigrationForNamespace("auth", &migration.Migration{MigrationName: "0001"}))

		mock.ExpectQuery(`SELECT namespace, name, applied_at FROM hypercube_migrations`).
			WillReturnError(assert.AnError)

		_, err := app.MigrationState(t.Context())
		require.Error(t, err)
		assert.Contains(t, err.Error(), `get migration state for namespace "auth"`)
		assert.ErrorIs(t, err, assert.AnError)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- registerMigrationForNamespace duplicate rejection ----

func TestRegisterMigrationForNamespace_RejectsDuplicateName(t *testing.T) {
	t.Run("second registration of the same (namespace, name) is rejected", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001_init"}))

		err := app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001_init"})

		require.Error(t, err)
		assert.Contains(t, err.Error(), `migration "0001_init" is already registered in namespace "auth"`)
	})

	t.Run("existing registration is left untouched after a rejected duplicate", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		original := &migration.Migration{MigrationName: "0001_init", Up: []string{"create table a"}}
		require.NoError(t, app.registerMigrationForNamespace("auth", original))

		err := app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001_init", Up: []string{"create table b"}})
		require.Error(t, err)

		got := app.migrations.GetNamespace("auth")
		require.Len(t, got, 1)
		assert.Equal(t, original, got[0], "the original migration must not be replaced")
	})

	t.Run("same name in a different namespace does not collide", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001_init"}))

		err := app.registerMigrationForNamespace("billing",
			&migration.Migration{MigrationName: "0001_init"})
		require.NoError(t, err)

		assert.Len(t, app.migrations.GetNamespace("auth"), 1)
		assert.Len(t, app.migrations.GetNamespace("billing"), 1)
	})

	t.Run("batch registration is atomic: a collision partway through registers none of the batch", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		require.NoError(t, app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0002_existing"}))

		err := app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001_new"},
			&migration.Migration{MigrationName: "0002_existing"}, // collides
			&migration.Migration{MigrationName: "0003_new"},
		)
		require.Error(t, err)

		got := app.migrations.GetNamespace("auth")
		require.Len(t, got, 1, "none of the new batch should be registered when any one of them collides")
		assert.Equal(t, "0002_existing", got[0].MigrationName)
	})

	t.Run("collision within the same batch (no prior registration) is also rejected", func(t *testing.T) {
		app, _ := newMockApp(t, "")

		err := app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001_dup"},
			&migration.Migration{MigrationName: "0001_dup"},
		)
		require.Error(t, err)
	})

	t.Run("collision within the same batch is rejected with a distinct message", func(t *testing.T) {
		app, _ := newMockApp(t, "")

		err := app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001_dup"},
			&migration.Migration{MigrationName: "0001_dup"},
		)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `migration "0001_dup" appears more than once in this registration call for namespace "auth"`)
	})

	t.Run("in-batch collision registers none of the batch", func(t *testing.T) {
		app, _ := newMockApp(t, "")

		err := app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001_first"},
			&migration.Migration{MigrationName: "0002_dup"},
			&migration.Migration{MigrationName: "0002_dup"},
		)
		require.Error(t, err)
		assert.Empty(t, app.migrations.GetNamespace("auth"), "no migration from the batch should be registered, including the ones before the collision")
	})

	t.Run("in-batch collision is detected even when the duplicate appears before the first occurrence in iteration order doesn't matter", func(t *testing.T) {
		app, _ := newMockApp(t, "")

		err := app.registerMigrationForNamespace("auth",
			&migration.Migration{MigrationName: "0001_a"},
			&migration.Migration{MigrationName: "0001_a"},
			&migration.Migration{MigrationName: "0002_b"},
		)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"0001_a" appears more than once`)
	})

	t.Run("RegisterMigration surfaces the same rejection", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		require.NoError(t, app.RegisterMigration(&migration.Migration{MigrationName: "0001"}))

		err := app.RegisterMigration(&migration.Migration{MigrationName: "0001"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "already registered")
	})
}

// ---- MigrateAllDown ----

func TestMigrateAllDown(t *testing.T) {
	t.Run("errors if Setup has not been called", func(t *testing.T) {
		app := &App{phase: phaseNew}
		err := app.MigrateAllDown(t.Context())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "did you forget to call Setup()")
	})

	t.Run("tears down non-plugin namespaces first, then plugins in reverse dependency order", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		app.phase = phaseSetup
		// dependency order from initPlugins: pluginA before pluginB
		// (pluginB depends on pluginA) -> reverse teardown: pluginB then pluginA
		app.plugins = []plugin.Plugin{
			&fakePlugin{name: "pluginA"},
			&fakePlugin{name: "pluginB"},
		}

		require.NoError(t, app.registerMigrationForNamespace("pluginA",
			&migration.Migration{MigrationName: "0001", Down: []string{"drop table pa"}}))
		require.NoError(t, app.registerMigrationForNamespace("pluginB",
			&migration.Migration{MigrationName: "0001", Down: []string{"drop table pb"}}))
		require.NoError(t, app.registerMigrationForNamespace(hostAppNamespace,
			&migration.Migration{MigrationName: "0001", Down: []string{"drop table dev"}}))

		// hostAppNamespace first (only non-plugin namespace)
		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery("SELECT namespace, name, applied_at").WithoutArgs().
			WillReturnRows(migrationHistoryRows([2]string{"pluginA", "0001"}, [2]string{hostAppNamespace, "0001"}, [2]string{"pluginB", "0001"}))
		mock.ExpectBegin()
		mock.ExpectExec(`drop table dev`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`DELETE FROM hypercube_migrations`).WithArgs(hostAppNamespace, "0001").
			WillReturnResult(sqlmock.NewResult(0, 1))

		mock.ExpectCommit()

		// pluginB torn down before pluginA (reverse dependency order)
		mock.ExpectBegin()
		mock.ExpectExec(`drop table pb`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`DELETE FROM hypercube_migrations`).WithArgs("pluginB", "0001").
			WillReturnResult(sqlmock.NewResult(0, 1))

		mock.ExpectCommit()

		mock.ExpectBegin()
		mock.ExpectExec(`drop table pa`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`DELETE FROM hypercube_migrations`).WithArgs("pluginA", "0001").
			WillReturnResult(sqlmock.NewResult(0, 1))

		mock.ExpectCommit()

		err := app.MigrateAllDown(t.Context())
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("stops at first namespace that fails", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		app.phase = phaseSetup
		app.plugins = []plugin.Plugin{&fakePlugin{name: "pluginA"}}

		require.NoError(t, app.registerMigrationForNamespace(hostAppNamespace,
			&migration.Migration{MigrationName: "0001", Down: []string{"bad sql"}}))
		require.NoError(t, app.registerMigrationForNamespace("pluginA",
			&migration.Migration{MigrationName: "0001", Down: []string{"drop table pa"}}))

		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_migrations`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery("SELECT namespace, name, applied_at").WithoutArgs().
			WillReturnRows(migrationHistoryRows([2]string{"pluginA", "0001"}, [2]string{hostAppNamespace, "0001"}))
		mock.ExpectBegin()
		mock.ExpectExec(`bad sql`).WillReturnError(assert.AnError)
		mock.ExpectRollback()

		err := app.MigrateAllDown(t.Context())
		require.Error(t, err)
		require.NoError(t, mock.ExpectationsWereMet()) // pluginA never reached
	})
}

// ---- RollbackSteps ----

func TestRollbackSteps(t *testing.T) {
	for _, steps := range []int{-1, 0, 1, 2, 3, 99} {
		t.Run(fmt.Sprintf("steps_%d", steps), func(t *testing.T) {
			app, mock := newMockApp(t, "postgres")
			names := []string{"003", "001", "002"} // Actual application order differs from name order.
			for _, name := range names {
				require.NoError(t, app.RegisterMigration(&migration.Migration{MigrationName: name, Down: []string{"DROP TABLE t" + name}}))
			}
			if steps > 0 {
				expectPostgresMigrationTable(mock)
				rows := sqlmock.NewRows([]string{"namespace", "name", "applied_at"})
				for i, name := range names {
					rows.AddRow("owner", name, time.Date(2026, 1, 3-i, 0, 0, 0, 0, time.UTC))
				}
				mock.ExpectQuery("SELECT namespace, name, applied_at").WithArgs("owner").WillReturnRows(rows)
				for _, name := range names[:min(steps, len(names))] {
					mock.ExpectBegin()
					mock.ExpectExec("DROP TABLE t" + name).WillReturnResult(sqlmock.NewResult(0, 0))
					mock.ExpectExec("DELETE FROM hypercube_migrations").WithArgs("owner", name).WillReturnResult(sqlmock.NewResult(0, 1))
					mock.ExpectCommit()
				}
			}
			require.NoError(t, app.RollbackSteps(t.Context(), "owner", steps))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestRollbackMissingMigrationPreflight(t *testing.T) {
	app, mock := newMockApp(t, "postgres")
	require.NoError(t, app.RegisterMigration(&migration.Migration{MigrationName: "003"}))
	expectPostgresMigrationTable(mock)
	mock.ExpectQuery("SELECT namespace, name, applied_at").WithArgs("owner").WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "applied_at"}).AddRow("owner", "003", time.Now()).AddRow("owner", "002", time.Now()))
	require.ErrorContains(t, app.RollbackSteps(t.Context(), "owner", 2), "not registered")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMySQLAppliedMigrationsReadsEpochSeconds(t *testing.T) {
	app, mock := newMockApp(t, "mysql")
	mock.ExpectQuery(regexp.QuoteMeta("SELECT namespace, name, UNIX_TIMESTAMP(applied_at) FROM hypercube_migrations ORDER BY applied_at DESC, name DESC")).
		WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "seconds"}).
			AddRow([]byte("owner"), []byte("001_A.sql"), []byte("1767225600")).
			AddRow([]byte("owner"), []byte("001_a.sql"), int64(1767225500)))
	got, err := app.AppliedMigrations(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, "001_A.sql", got[0].Name)
	require.Equal(t, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), *got[0].AppliedAt)
	require.Equal(t, "001_a.sql", got[1].Name)
	require.Equal(t, time.Unix(1767225500, 0).UTC(), *got[1].AppliedAt)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAppliedMigrationsWithoutNamespace(t *testing.T) {
	app, mock := newMockApp(t, "postgres")
	mock.ExpectQuery(regexp.QuoteMeta("SELECT namespace, name, applied_at FROM hypercube_migrations ORDER BY applied_at DESC, name DESC")).WithoutArgs().WillReturnRows(sqlmock.NewRows([]string{"namespace", "name", "applied_at"}))
	got, err := app.AppliedMigrations(t.Context())
	require.NoError(t, err)
	require.Empty(t, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMigrationHistoryFailureRollsBack(t *testing.T) {
	for _, up := range []bool{true, false} {
		t.Run(map[bool]string{true: "up", false: "down"}[up], func(t *testing.T) {
			app, mock := newMockApp(t, "postgres")
			require.NoError(t, app.RegisterMigration(&migration.Migration{MigrationName: "001", Up: []string{"CREATE TABLE users"}, Down: []string{"DROP TABLE users"}}))
			expectPostgresMigrationTable(mock)
			if up {
				mock.ExpectQuery("SELECT EXISTS").WithArgs("owner", "001").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			} else {
				mock.ExpectQuery("SELECT namespace, name, applied_at").WithArgs("owner").WillReturnRows(migrationHistoryRows([2]string{"owner", "001"}))
			}
			mock.ExpectBegin()
			query, history := "CREATE TABLE users", "INSERT INTO hypercube_migrations"
			if !up {
				query, history = "DROP TABLE users", "DELETE FROM hypercube_migrations"
			}
			mock.ExpectExec(query).WillReturnResult(sqlmock.NewResult(0, 0))
			cause := errors.New("history write failed")
			mock.ExpectExec(history).WithArgs("owner", "001").WillReturnError(cause)
			mock.ExpectRollback()
			var err error
			if up {
				err = app.RunMigrationsUpTo(t.Context(), "owner", "001")
			} else {
				err = app.RunMigrationsDownTo(t.Context(), "owner", "")
			}
			require.ErrorIs(t, err, cause)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestMigrationsHonorCanceledContext(t *testing.T) {
	app, mock := newMockApp(t, "postgres")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, app.RunMigrationsUpTo(ctx, "owner", "001"), context.Canceled)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMigrateAllDownPreflightsRemovedPlugin(t *testing.T) {
	app, mock := newMockApp(t, "")
	require.NoError(t, app.RegisterMigration(&migration.Migration{MigrationName: "001", Down: []string{"DROP TABLE users"}}))
	require.NoError(t, app.Setup(t.Context()))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT namespace, name, applied_at").WithoutArgs().
		WillReturnRows(migrationHistoryRows([2]string{hostAppNamespace, "001"}, [2]string{"removed_plugin", "001"}))
	require.ErrorContains(t, app.MigrateAllDown(t.Context()), `not registered in namespace "removed_plugin"`)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAppliedMigrationsPropagatesReadFailure(t *testing.T) {
	app, mock := newMockApp(t, "mysql")
	mock.ExpectQuery("SELECT namespace, name, UNIX_TIMESTAMP").WillReturnError(assert.AnError)
	_, err := app.AppliedMigrations(t.Context())
	require.ErrorIs(t, err, assert.AnError)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMigrationExecutionUsesRegistrationSnapshot(t *testing.T) {
	for _, operation := range []string{"up", "down", "steps"} {
		t.Run(operation, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			started := make(chan struct{})
			registered := make(chan struct{})
			// Register a migration after execution reaches its first database call.
			matcher := sqlmock.QueryMatcherFunc(func(expected, actual string) error {
				if strings.Contains(actual, "CREATE TABLE IF NOT EXISTS") {
					close(started)
					select {
					case <-registered:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return sqlmock.QueryMatcherRegexp.Match(expected, actual)
			})
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(matcher))
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			app := &App{database: db, dialect: database.SQLite}
			mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
			if operation == "steps" {
				mock.ExpectQuery("SELECT namespace, name, applied_at").WithArgs(hostAppNamespace).
					WillReturnRows(migrationHistoryRows([2]string{hostAppNamespace, "late"}))
			}
			var registrationErr error
			go func() {
				defer close(registered)
				select {
				case <-started:
					registrationErr = app.RegisterMigration(&migration.Migration{MigrationName: "late"})
				case <-ctx.Done():
					registrationErr = ctx.Err()
				}
			}()
			switch operation {
			case "up":
				err = app.RunMigrationsUpTo(ctx, hostAppNamespace, "late")
			case "down":
				err = app.RunMigrationsDownTo(ctx, hostAppNamespace, "late")
			case "steps":
				err = app.RollbackSteps(ctx, hostAppNamespace, 1)
			}
			cancel()
			<-registered
			require.NoError(t, registrationErr)
			if operation == "steps" {
				require.ErrorContains(t, err, "not registered")
			} else {
				require.ErrorContains(t, err, "not found")
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestAppliedMigrationsChecksWhichMySQLTableIsMissing(t *testing.T) {
	for _, absent := range []bool{true, false} {
		t.Run(fmt.Sprintf("history_absent_%t", absent), func(t *testing.T) {
			app, mock := newMockApp(t, "mysql")
			cause := errors.New("Error 1146 (42S02): missing table")
			mock.ExpectQuery("SELECT namespace, name, UNIX_TIMESTAMP").WillReturnError(cause)
			mock.ExpectQuery("FROM information_schema.tables").WithoutArgs().
				WillReturnRows(sqlmock.NewRows([]string{"absent"}).AddRow(absent))
			got, err := app.AppliedMigrations(t.Context())
			if absent {
				require.NoError(t, err)
				require.Empty(t, got)
			} else {
				require.ErrorIs(t, err, cause)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
