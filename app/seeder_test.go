package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/seeder"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// trackingFakeSeeder records how many times Run was invoked, and can
// be made to fail on demand.
type trackingFakeSeeder struct {
	name    string
	runs    int
	failErr error
}

func (s *trackingFakeSeeder) Name() string { return s.name }
func (s *trackingFakeSeeder) Run(ctx context.Context, _ *seeder.App) error {
	s.runs++
	return s.failErr
}

// ---- registration ----

func TestRegisterSeeder(t *testing.T) {
	app, _ := newMockApp(t, "")

	s1 := &trackingFakeSeeder{name: "0001_users"}
	s2 := &trackingFakeSeeder{name: "0002_roles"}

	err := app.RegisterSeeder(s1, s2)
	require.NoError(t, err)

	got := app.Seeders()
	require.Len(t, got, 2)
	assert.Equal(t, hostAppNamespace, got[0].Namespace)
	assert.Equal(t, "0001_users", got[0].Item.Name())
	assert.Equal(t, hostAppNamespace, got[1].Namespace)
	assert.Equal(t, "0002_roles", got[1].Item.Name())
}

func TestRegisterSeederForNamespace_Appends(t *testing.T) {
	app, _ := newMockApp(t, "")

	require.NoError(t, app.registerSeederForNamespace("pluginA", &trackingFakeSeeder{name: "0001"}))
	require.NoError(t, app.registerSeederForNamespace("pluginB", &trackingFakeSeeder{name: "0001"}))

	got := app.Seeders()
	require.Len(t, got, 2)
	assert.Equal(t, "pluginA", got[0].Namespace)
	assert.Equal(t, "pluginB", got[1].Namespace)
}

// ---- ensureSeedersTable ----

func TestEnsureSeedersTable(t *testing.T) {
	app, mock := newMockApp(t, "")

	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_seeders`).
		WillReturnResult(sqlmock.NewResult(0, 0))

	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_seeder_claims`).WillReturnResult(sqlmock.NewResult(0, 0))

	err := app.ensureSeedersTable(t.Context())
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestEnsureSeedersTableDialects(t *testing.T) {
	t.Run("postgres uses text keys and timestamps with time zone", func(t *testing.T) {
		app, mock := newMockApp(t, "postgres")
		mock.ExpectExec(`DO \$setup\$ BEGIN PERFORM pg_advisory_xact_lock\(hashtext\('hypercube_seeders.schema'\)\); CREATE TABLE IF NOT EXISTS hypercube_seeders \( namespace TEXT NOT NULL, name TEXT NOT NULL, run_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP, PRIMARY KEY \(namespace, name\)\); CREATE TABLE IF NOT EXISTS hypercube_seeder_claims \( namespace TEXT NOT NULL, name TEXT NOT NULL, token VARCHAR\(36\) NOT NULL, PRIMARY KEY \(namespace, name\)\); END \$setup\$`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		require.NoError(t, app.ensureSeedersTable(t.Context()))
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("mysql uses binary keys", func(t *testing.T) {
		app, mock := newMockApp(t, "mysql")
		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_seeders \( namespace VARBINARY\(764\) NOT NULL, name VARBINARY\(764\) NOT NULL`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_seeder_claims \( namespace VARBINARY\(764\) NOT NULL, name VARBINARY\(764\) NOT NULL`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		require.NoError(t, app.ensureSeedersTable(t.Context()))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestEnsureSeedersTable_Error(t *testing.T) {
	app, mock := newMockApp(t, "")

	mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_seeders`).
		WillReturnError(assert.AnError)

	err := app.ensureSeedersTable(t.Context())
	assert.ErrorIs(t, err, assert.AnError)
	require.NoError(t, mock.ExpectationsWereMet())
}

// ---- hasSeederRunRecord ----

func TestHasSeederRunRecord(t *testing.T) {
	t.Run("true, unknown dialect uses ? placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM hypercube_seeders WHERE namespace = \? AND name = \?\)`).
			WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

		ran, err := app.hasSeederRunRecord(t.Context(), "auth", "0001")
		require.NoError(t, err)
		assert.True(t, ran)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("false", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM hypercube_seeders WHERE namespace = \? AND name = \?\)`).
			WithArgs("auth", "0002").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

		ran, err := app.hasSeederRunRecord(t.Context(), "auth", "0002")
		require.NoError(t, err)
		assert.False(t, ran)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("postgres dialect uses $1 $2 placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "postgres")
		mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM hypercube_seeders WHERE namespace = \$1 AND name = \$2\)`).
			WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

		ran, err := app.hasSeederRunRecord(t.Context(), "auth", "0001")
		require.NoError(t, err)
		assert.True(t, ran)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("query error propagates", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		mock.ExpectQuery(`SELECT EXISTS`).WillReturnError(assert.AnError)

		_, err := app.hasSeederRunRecord(t.Context(), "auth", "0001")
		assert.ErrorIs(t, err, assert.AnError)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- recordSeederRun / deleteSeederRunRecord ----

func TestRecordSeederRun(t *testing.T) {
	t.Run("unknown dialect uses ? placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		mock.ExpectExec(`INSERT INTO hypercube_seeders \(namespace, name\) VALUES \(\?, \?\)`).
			WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := app.recordSeederRun(t.Context(), "auth", "0001")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("postgres dialect uses $1 $2 placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "postgres")
		mock.ExpectExec(`INSERT INTO hypercube_seeders \(namespace, name\) VALUES \(\$1, \$2\)`).
			WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := app.recordSeederRun(t.Context(), "auth", "0001")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("error propagates", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		mock.ExpectExec(`INSERT INTO hypercube_seeders`).WillReturnError(assert.AnError)

		err := app.recordSeederRun(t.Context(), "auth", "0001")
		assert.ErrorIs(t, err, assert.AnError)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestDeleteSeederRunRecord(t *testing.T) {
	t.Run("unknown dialect uses ? placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		mock.ExpectExec(`DELETE FROM hypercube_seeders WHERE namespace = \? AND name = \?`).
			WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := app.deleteSeederRunRecord(t.Context(), "auth", "0001")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("postgres dialect uses $1 $2 placeholders", func(t *testing.T) {
		app, mock := newMockApp(t, "postgres")
		mock.ExpectExec(`DELETE FROM hypercube_seeders WHERE namespace = \$1 AND name = \$2`).
			WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := app.deleteSeederRunRecord(t.Context(), "auth", "0001")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("error propagates", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		mock.ExpectExec(`DELETE FROM hypercube_seeders`).WillReturnError(assert.AnError)

		err := app.deleteSeederRunRecord(t.Context(), "auth", "0001")
		assert.ErrorIs(t, err, assert.AnError)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- RunSeeder ----

func expectSQLiteSeederClaim(mock sqlmock.Sqlmock, namespace, name string) {
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS hypercube_seeders").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS hypercube_seeder_claims").WillReturnResult(sqlmock.NewResult(0, 0))
	expectSeederClaim(mock, namespace, name)
}

func expectSeederClaim(mock sqlmock.Sqlmock, namespace, name string) {
	mock.ExpectExec("INSERT INTO hypercube_seeder_claims").WithArgs(namespace, name, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
}

func expectSeederRelease(mock sqlmock.Sqlmock, namespace, name string) {
	mock.ExpectExec("DELETE FROM hypercube_seeder_claims").WithArgs(namespace, name, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
}

func TestRunSeeder(t *testing.T) {
	t.Run("not yet run: runs and records", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		s := &trackingFakeSeeder{name: "0001"}
		require.NoError(t, app.registerSeederForNamespace("auth", s))

		expectSQLiteSeederClaim(mock, "auth", "0001")
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectExec(`INSERT INTO hypercube_seeders`).WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))
		expectSeederRelease(mock, "auth", "0001")

		err := app.RunSeeder(t.Context(), "auth", "0001", false)
		require.NoError(t, err)
		assert.Equal(t, 1, s.runs)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("already run, not forced: skipped without running or re-recording", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		s := &trackingFakeSeeder{name: "0001"}
		require.NoError(t, app.registerSeederForNamespace("auth", s))

		expectSQLiteSeederClaim(mock, "auth", "0001")
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		expectSeederRelease(mock, "auth", "0001")
		// no INSERT/DELETE expected

		err := app.RunSeeder(t.Context(), "auth", "0001", false)
		require.NoError(t, err)
		assert.Equal(t, 0, s.runs)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("already run, forced: hasSeederRunRecord not even checked, runs again, clears then re-records", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		s := &trackingFakeSeeder{name: "0001"}
		require.NoError(t, app.registerSeederForNamespace("auth", s))

		expectSQLiteSeederClaim(mock, "auth", "0001")
		// no SELECT EXISTS: force skips the hasSeederRunRecord check entirely
		mock.ExpectBegin()

		mock.ExpectExec(`DELETE FROM hypercube_seeders`).WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`INSERT INTO hypercube_seeders`).WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		mock.ExpectCommit()
		expectSeederRelease(mock, "auth", "0001")

		err := app.RunSeeder(t.Context(), "auth", "0001", true)
		require.NoError(t, err)
		assert.Equal(t, 1, s.runs)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("seeder not found in namespace", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		err := app.RunSeeder(t.Context(), "auth", "does-not-exist", false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `seeder "does-not-exist" not found in namespace "auth"`)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("seeder Run failure: no record written, error wrapped", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		s := &trackingFakeSeeder{name: "0001", failErr: assert.AnError}
		require.NoError(t, app.registerSeederForNamespace("auth", s))

		expectSQLiteSeederClaim(mock, "auth", "0001")
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		expectSeederRelease(mock, "auth", "0001")
		// no INSERT expected: Run failed

		err := app.RunSeeder(t.Context(), "auth", "0001", false)
		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.Contains(t, err.Error(), `run seeder "auth"/"0001"`)
		assert.Equal(t, 1, s.runs) // it did attempt to run
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("ensureSeedersTable failure short-circuits", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerSeederForNamespace("auth", &trackingFakeSeeder{name: "0001"}))
		mock.ExpectExec(`CREATE TABLE IF NOT EXISTS hypercube_seeders`).
			WillReturnError(assert.AnError)

		err := app.RunSeeder(t.Context(), "auth", "0001", false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ensure seeders table")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("hasSeederRunRecord query failure propagates without running seeder", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		s := &trackingFakeSeeder{name: "0001"}
		require.NoError(t, app.registerSeederForNamespace("auth", s))

		expectSQLiteSeederClaim(mock, "auth", "0001")
		mock.ExpectQuery(`SELECT EXISTS`).WillReturnError(assert.AnError)
		expectSeederRelease(mock, "auth", "0001")

		err := app.RunSeeder(t.Context(), "auth", "0001", false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "check run state")
		assert.Equal(t, 0, s.runs)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- RunSeedersForNamespace ----

func TestRunSeedersForNamespace(t *testing.T) {
	t.Run("runs all not-yet-run seeders in name order", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		s1 := &trackingFakeSeeder{name: "0001"}
		s2 := &trackingFakeSeeder{name: "0002"}
		require.NoError(t, app.registerSeederForNamespace("auth", s2, s1)) // registered out of order

		expectSQLiteSeederClaim(mock, "auth", "0001")
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectExec(`INSERT INTO hypercube_seeders`).WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))
		expectSeederRelease(mock, "auth", "0001")

		expectSQLiteSeederClaim(mock, "auth", "0002")
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0002").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectExec(`INSERT INTO hypercube_seeders`).WithArgs("auth", "0002").
			WillReturnResult(sqlmock.NewResult(1, 1))
		expectSeederRelease(mock, "auth", "0002")

		err := app.RunSeedersForNamespace(t.Context(), "auth", false)
		require.NoError(t, err)
		assert.Equal(t, 1, s1.runs)
		assert.Equal(t, 1, s2.runs)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("stops at first failure, later seeders not attempted", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		s1 := &trackingFakeSeeder{name: "0001", failErr: assert.AnError}
		s2 := &trackingFakeSeeder{name: "0002"}
		require.NoError(t, app.registerSeederForNamespace("auth", s1, s2))

		expectSQLiteSeederClaim(mock, "auth", "0001")
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		expectSeederRelease(mock, "auth", "0001")
		// insert never happens: Run failed

		err := app.RunSeedersForNamespace(t.Context(), "auth", false)
		require.Error(t, err)
		assert.Equal(t, 1, s1.runs)
		assert.Equal(t, 0, s2.runs) // never attempted
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("empty namespace is a no-op", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		err := app.RunSeedersForNamespace(t.Context(), "empty-namespace", false)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("force re-runs all seeders regardless of prior state", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		s1 := &trackingFakeSeeder{name: "0001"}
		require.NoError(t, app.registerSeederForNamespace("auth", s1))

		expectSQLiteSeederClaim(mock, "auth", "0001")
		// no SELECT EXISTS under force
		mock.ExpectBegin()

		mock.ExpectExec(`DELETE FROM hypercube_seeders`).WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`INSERT INTO hypercube_seeders`).WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		mock.ExpectCommit()
		expectSeederRelease(mock, "auth", "0001")

		err := app.RunSeedersForNamespace(t.Context(), "auth", true)
		require.NoError(t, err)
		assert.Equal(t, 1, s1.runs)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- SeedAll ----

func TestSeedAll(t *testing.T) {
	t.Run("errors if Setup has not been called", func(t *testing.T) {
		app := &App{phase: phaseNew}
		err := app.SeedAll(t.Context(), false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "did you forget to call Setup()")
	})

	t.Run("seeds plugin namespaces first in plugin order, then remaining namespaces", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		app.phase = phaseSetup
		app.plugins = []plugin.Plugin{
			&fakePlugin{name: "pluginB"},
			&fakePlugin{name: "pluginA"}, // order must be preserved, not re-sorted
		}

		sb := &trackingFakeSeeder{name: "0001"}
		sa := &trackingFakeSeeder{name: "0001"}
		sdev := &trackingFakeSeeder{name: "0001"}
		require.NoError(t, app.registerSeederForNamespace("pluginB", sb))
		require.NoError(t, app.registerSeederForNamespace("pluginA", sa))
		require.NoError(t, app.registerSeederForNamespace(hostAppNamespace, sdev))

		// pluginB first
		expectSQLiteSeederClaim(mock, "pluginB", "0001")
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("pluginB", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectExec(`INSERT INTO hypercube_seeders`).WithArgs("pluginB", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))
		expectSeederRelease(mock, "pluginB", "0001")

		// pluginA second
		expectSQLiteSeederClaim(mock, "pluginA", "0001")
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("pluginA", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectExec(`INSERT INTO hypercube_seeders`).WithArgs("pluginA", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))
		expectSeederRelease(mock, "pluginA", "0001")

		// frameworkDevNamespace last
		expectSQLiteSeederClaim(mock, hostAppNamespace, "0001")
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs(hostAppNamespace, "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectExec(`INSERT INTO hypercube_seeders`).WithArgs(hostAppNamespace, "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))
		expectSeederRelease(mock, hostAppNamespace, "0001")

		err := app.SeedAll(t.Context(), false)
		require.NoError(t, err)
		assert.Equal(t, 1, sb.runs)
		assert.Equal(t, 1, sa.runs)
		assert.Equal(t, 1, sdev.runs)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("stops at first namespace that fails", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		app.phase = phaseSetup
		app.plugins = []plugin.Plugin{&fakePlugin{name: "pluginA"}}

		sa := &trackingFakeSeeder{name: "0001", failErr: assert.AnError}
		sdev := &trackingFakeSeeder{name: "0001"}
		require.NoError(t, app.registerSeederForNamespace("pluginA", sa))
		require.NoError(t, app.registerSeederForNamespace(hostAppNamespace, sdev))

		expectSQLiteSeederClaim(mock, "pluginA", "0001")
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("pluginA", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		expectSeederRelease(mock, "pluginA", "0001")
		// insert never happens: Run failed

		err := app.SeedAll(t.Context(), false)
		require.Error(t, err)
		assert.Equal(t, 1, sa.runs)
		assert.Equal(t, 0, sdev.runs) // frameworkDevNamespace never reached
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("force propagates to every namespace", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		app.phase = phaseSetup
		app.plugins = []plugin.Plugin{&fakePlugin{name: "pluginA"}}

		sa := &trackingFakeSeeder{name: "0001"}
		require.NoError(t, app.registerSeederForNamespace("pluginA", sa))

		expectSQLiteSeederClaim(mock, "pluginA", "0001")
		// no SELECT EXISTS: forced
		mock.ExpectBegin()

		mock.ExpectExec(`DELETE FROM hypercube_seeders`).WithArgs("pluginA", "0001").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`INSERT INTO hypercube_seeders`).WithArgs("pluginA", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))

		mock.ExpectCommit()
		expectSeederRelease(mock, "pluginA", "0001")

		err := app.SeedAll(t.Context(), true)
		require.NoError(t, err)
		assert.Equal(t, 1, sa.runs)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestRegisterSeederForNamespace_OverridesExistingByName(t *testing.T) {
	t.Run("re-registering the same (namespace, name) replaces in place, does not append", func(t *testing.T) {
		app, _ := newMockApp(t, "")

		original := &trackingFakeSeeder{name: "0001_users"}
		replacement := &trackingFakeSeeder{name: "0001_users"}

		require.NoError(t, app.registerSeederForNamespace("auth", original))
		require.NoError(t, app.registerSeederForNamespace("auth", replacement))

		got := app.Seeders()
		require.Len(t, got, 1, "must not accumulate duplicate entries for the same namespace+name")
		assert.Same(t, replacement, got[0].Item, "the later registration must win")
	})

	t.Run("replacement preserves original position in registration order", func(t *testing.T) {
		app, _ := newMockApp(t, "")

		s1 := &trackingFakeSeeder{name: "0001"}
		s2 := &trackingFakeSeeder{name: "0002"}
		s3 := &trackingFakeSeeder{name: "0003"}
		require.NoError(t, app.registerSeederForNamespace("auth", s1, s2, s3))

		replacement := &trackingFakeSeeder{name: "0002"}
		require.NoError(t, app.registerSeederForNamespace("auth", replacement))

		got := app.Seeders()
		require.Len(t, got, 3)
		assert.Same(t, s1, got[0].Item)
		assert.Same(t, replacement, got[1].Item, "replacement should occupy the original slot, not move to the end")
		assert.Same(t, s3, got[2].Item)
	})

	t.Run("same name in a different namespace is not affected", func(t *testing.T) {
		app, _ := newMockApp(t, "")

		authSeeder := &trackingFakeSeeder{name: "init"}
		billingSeeder := &trackingFakeSeeder{name: "init"}

		require.NoError(t, app.registerSeederForNamespace("auth", authSeeder))
		require.NoError(t, app.registerSeederForNamespace("billing", billingSeeder))

		seeders := app.Seeders()
		require.Equal(t, len(seeders), 2, "same seeder name in different namespaces must both be kept")

		s1, ok1 := seeders.Get("auth", "init")
		s2, ok2 := seeders.Get("billing", "init")
		assert.True(t, ok1)
		assert.True(t, ok2)
		assert.Same(t, authSeeder, s1)
		assert.Same(t, billingSeeder, s2)
	})

	t.Run("GetSeeder returns the replacement after override", func(t *testing.T) {
		app, _ := newMockApp(t, "")

		original := &trackingFakeSeeder{name: "0001"}
		replacement := &trackingFakeSeeder{name: "0001"}
		require.NoError(t, app.registerSeederForNamespace("auth", original))
		require.NoError(t, app.registerSeederForNamespace("auth", replacement))

		got, ok := app.Seeders().Get("auth", "0001")
		require.True(t, ok)
		assert.Same(t, replacement, got)
	})

	t.Run("RunSeedersForNamespace runs the replacement, not the original, exactly once", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		original := &trackingFakeSeeder{name: "0001"}
		replacement := &trackingFakeSeeder{name: "0001"}
		require.NoError(t, app.registerSeederForNamespace("auth", original))
		require.NoError(t, app.registerSeederForNamespace("auth", replacement))

		expectSQLiteSeederClaim(mock, "auth", "0001")
		mock.ExpectQuery(`SELECT EXISTS`).WithArgs("auth", "0001").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectExec(`INSERT INTO hypercube_seeders`).WithArgs("auth", "0001").
			WillReturnResult(sqlmock.NewResult(1, 1))
		expectSeederRelease(mock, "auth", "0001")

		err := app.RunSeedersForNamespace(t.Context(), "auth", false)
		require.NoError(t, err)

		assert.Equal(t, 0, original.runs, "the overridden original must never run")
		assert.Equal(t, 1, replacement.runs, "only the replacement should run")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("registering multiple seeders in one call, one of which overrides", func(t *testing.T) {
		app, _ := newMockApp(t, "")

		existing := &trackingFakeSeeder{name: "0001"}
		require.NoError(t, app.registerSeederForNamespace("auth", existing))

		replacement := &trackingFakeSeeder{name: "0001"}
		brandNew := &trackingFakeSeeder{name: "0002"}
		require.NoError(t, app.registerSeederForNamespace("auth", replacement, brandNew))

		got := app.Seeders()
		require.Len(t, got, 2)

		s1, ok1 := got.Get("auth", "0001")
		s2, ok2 := got.Get("auth", "0002")
		assert.True(t, ok1)
		assert.True(t, ok2)
		assert.Same(t, replacement, s1)
		assert.Same(t, brandNew, s2)
	})
}

// ---- orderedSeederNamespaces ----

func TestOrderedSeederNamespaces(t *testing.T) {
	t.Run("plugins first in dependency order, then remaining sorted", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		app.plugins = []plugin.Plugin{
			&fakePlugin{name: "pluginB"},
			&fakePlugin{name: "pluginA"}, // order must be preserved
		}

		require.NoError(t, app.registerSeederForNamespace("pluginB", &trackingFakeSeeder{name: "0001"}))
		require.NoError(t, app.registerSeederForNamespace("pluginA", &trackingFakeSeeder{name: "0001"}))
		require.NoError(t, app.registerSeederForNamespace(hostAppNamespace, &trackingFakeSeeder{name: "0001"}))
		require.NoError(t, app.registerSeederForNamespace("zzz-no-plugin", &trackingFakeSeeder{name: "0001"}))

		_, got := app.groupedSeeders()
		assert.Equal(t, []string{"pluginB", "pluginA", hostAppNamespace, "zzz-no-plugin"}, got)
	})

	t.Run("plugin with no registered seeders is skipped", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		app.plugins = []plugin.Plugin{&fakePlugin{name: "pluginA"}}
		require.NoError(t, app.registerSeederForNamespace(hostAppNamespace, &trackingFakeSeeder{name: "0001"}))

		_, got := app.groupedSeeders()
		assert.Equal(t, []string{hostAppNamespace}, got)
	})

	t.Run("no plugins, only sorted remainder", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		require.NoError(t, app.registerSeederForNamespace("billing", &trackingFakeSeeder{name: "0001"}))
		require.NoError(t, app.registerSeederForNamespace("auth", &trackingFakeSeeder{name: "0001"}))

		_, got := app.groupedSeeders()
		assert.Equal(t, []string{"auth", "billing"}, got)
	})

	t.Run("no seeders registered at all", func(t *testing.T) {
		app, _ := newMockApp(t, "")
		app.plugins = []plugin.Plugin{&fakePlugin{name: "pluginA"}}

		_, got := app.groupedSeeders()
		assert.Empty(t, got)
	})
}

// ---- seederRunTimes ----

func TestSeederRunTimes(t *testing.T) {
	t.Run("returns name -> run_at map, unknown dialect uses ? placeholder", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders WHERE namespace = \?`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"name", "run_at"}).
				AddRow("0001", t1).
				AddRow("0002", t2))

		got, err := app.seederRunTimes(t.Context(), "auth")
		require.NoError(t, err)
		assert.Equal(t, map[string]time.Time{"0001": t1, "0002": t2}, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("postgres dialect uses $1 placeholder", func(t *testing.T) {
		app, mock := newMockApp(t, "postgres")

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders WHERE namespace = \$1`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"name", "run_at"}))

		got, err := app.seederRunTimes(t.Context(), "auth")
		require.NoError(t, err)
		assert.Empty(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("empty result set", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders WHERE namespace = \?`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"name", "run_at"}))

		got, err := app.seederRunTimes(t.Context(), "auth")
		require.NoError(t, err)
		assert.Empty(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("query error propagates", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders`).
			WillReturnError(assert.AnError)

		_, err := app.seederRunTimes(t.Context(), "auth")
		assert.ErrorIs(t, err, assert.AnError)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("row scan error propagates", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders WHERE namespace = \?`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"name", "run_at"}).
				AddRow("0001", "not-a-time"))

		_, err := app.seederRunTimes(t.Context(), "auth")
		require.Error(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- namespaceSeederState ----

func TestNamespaceSeederState(t *testing.T) {
	t.Run("mix of run and pending", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerSeederForNamespace("auth",
			&trackingFakeSeeder{name: "0001"},
			&trackingFakeSeeder{name: "0002"},
			&trackingFakeSeeder{name: "0003"},
		))

		t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders WHERE namespace = \?`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"name", "run_at"}).
				AddRow("0001", t1).
				AddRow("0002", t2))
			// 0003 not run

		state, err := app.namespaceSeederState(t.Context(), "auth", app.Seeders().GetNamespace("auth"))
		require.NoError(t, err)

		assert.Equal(t, "auth", state.Namespace)
		assert.Equal(t, 1, state.Pending)
		require.Len(t, state.Statuses, 3)

		assert.Equal(t, SeederStatus{Namespace: "auth", Name: "0001", HasRun: true, RanAt: &t1}, state.Statuses[0])
		assert.Equal(t, SeederStatus{Namespace: "auth", Name: "0002", HasRun: true, RanAt: &t2}, state.Statuses[1])
		assert.Equal(t, SeederStatus{Namespace: "auth", Name: "0003", HasRun: false, RanAt: nil}, state.Statuses[2])

		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("nothing run", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerSeederForNamespace("auth", &trackingFakeSeeder{name: "0001"}))

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders WHERE namespace = \?`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"name", "run_at"}))

		state, err := app.namespaceSeederState(t.Context(), "auth", app.Seeders().GetNamespace("auth"))
		require.NoError(t, err)
		assert.Equal(t, 1, state.Pending)
		assert.False(t, state.Statuses[0].HasRun)
		assert.Nil(t, state.Statuses[0].RanAt)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("everything run", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerSeederForNamespace("auth",
			&trackingFakeSeeder{name: "0001"},
			&trackingFakeSeeder{name: "0002"},
		))

		t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders WHERE namespace = \?`).
			WithArgs("auth").
			WillReturnRows(sqlmock.NewRows([]string{"name", "run_at"}).
				AddRow("0001", t1).
				AddRow("0002", t2))

		state, err := app.namespaceSeederState(t.Context(), "auth", app.Seeders().GetNamespace("auth"))
		require.NoError(t, err)
		assert.Equal(t, 0, state.Pending)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("namespace with no registered seeders", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders WHERE namespace = \?`).
			WithArgs("empty-namespace").
			WillReturnRows(sqlmock.NewRows([]string{"name", "run_at"}))

		state, err := app.namespaceSeederState(t.Context(), "empty-namespace", app.Seeders().GetNamespace("empty-namespace"))
		require.NoError(t, err)
		assert.Equal(t, "empty-namespace", state.Namespace)
		assert.Equal(t, 0, state.Pending)
		assert.Empty(t, state.Statuses)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("seederRunTimes error propagates", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerSeederForNamespace("auth", &trackingFakeSeeder{name: "0001"}))

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders`).
			WillReturnError(assert.AnError)

		_, err := app.namespaceSeederState(t.Context(), "auth", app.Seeders().GetNamespace("auth"))
		assert.ErrorIs(t, err, assert.AnError)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// ---- SeederState ----

func TestSeederState(t *testing.T) {
	t.Run("missing history reports registered seeders as pending", func(t *testing.T) {
		app, mock := newMockApp(t, "sqlite")
		require.NoError(t, app.RegisterSeeder(&trackingFakeSeeder{name: "0001"}))
		mock.ExpectQuery("SELECT name, run_at").WillReturnError(errors.New("no such table: hypercube_seeders"))
		got, err := app.SeederState(t.Context())
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, 1, got[0].Pending)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("no namespaces registered returns empty slice, no error", func(t *testing.T) {
		app, mock := newMockApp(t, "")

		got, err := app.SeederState(t.Context())
		require.NoError(t, err)
		assert.Empty(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("aggregates state across multiple namespaces in plugin-first order", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		app.plugins = []plugin.Plugin{&fakePlugin{name: "pluginA"}}

		require.NoError(t, app.registerSeederForNamespace("pluginA",
			&trackingFakeSeeder{name: "0001"},
			&trackingFakeSeeder{name: "0002"},
		))
		require.NoError(t, app.registerSeederForNamespace(hostAppNamespace,
			&trackingFakeSeeder{name: "0001"},
		))

		t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders WHERE namespace = \?`).
			WithArgs("pluginA").
			WillReturnRows(sqlmock.NewRows([]string{"name", "run_at"}).
				AddRow("0001", t1))

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders WHERE namespace = \?`).
			WithArgs(hostAppNamespace).
			WillReturnRows(sqlmock.NewRows([]string{"name", "run_at"}))

		got, err := app.SeederState(t.Context())
		require.NoError(t, err)
		require.Len(t, got, 2)

		assert.Equal(t, "pluginA", got[0].Namespace)
		assert.Equal(t, 1, got[0].Pending)

		assert.Equal(t, hostAppNamespace, got[1].Namespace)
		assert.Equal(t, 1, got[1].Pending)

		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("per-namespace query error is wrapped with namespace context", func(t *testing.T) {
		app, mock := newMockApp(t, "")
		require.NoError(t, app.registerSeederForNamespace("auth", &trackingFakeSeeder{name: "0001"}))

		mock.ExpectQuery(`SELECT name, run_at FROM hypercube_seeders`).
			WillReturnError(assert.AnError)

		_, err := app.SeederState(t.Context())
		require.Error(t, err)
		assert.Contains(t, err.Error(), `get seeder state for namespace "auth"`)
		assert.ErrorIs(t, err, assert.AnError)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

type contextSeeder struct{ run func(context.Context) error }

func (contextSeeder) Name() string                                   { return "context" }
func (s contextSeeder) Run(ctx context.Context, _ *seeder.App) error { return s.run(ctx) }

func TestRunSeederContext(t *testing.T) {
	app, mock := newMockApp(t, "postgres")
	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "value")
	require.NoError(t, app.RegisterSeeder(contextSeeder{run: func(got context.Context) error { require.Equal(t, ctx, got); return nil }}))
	mock.ExpectExec(`DO \$setup\$`).WillReturnResult(sqlmock.NewResult(0, 0))
	expectSeederClaim(mock, "owner", "context")
	mock.ExpectQuery("SELECT EXISTS").WithArgs("owner", "context").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec("INSERT INTO hypercube_seeders").WithArgs("owner", "context").WillReturnResult(sqlmock.NewResult(0, 1))
	expectSeederRelease(mock, "owner", "context")
	require.NoError(t, app.RunSeeder(ctx, "owner", "context", false))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeederKeyLimits(t *testing.T) {
	app, _ := newMockApp(t, "mysql")
	key := strings.Repeat("🌍", 191)
	original := &trackingFakeSeeder{name: key}
	require.NoError(t, app.registerSeederForNamespace(key, original))
	require.ErrorContains(t, app.registerSeederForNamespace(key, &trackingFakeSeeder{name: key}, &trackingFakeSeeder{name: key + "a"}), "764 bytes")
	require.ErrorContains(t, app.registerSeederForNamespace(key+"a", original), "764 bytes")
	entries := app.Seeders()
	require.Len(t, entries, 1)
	require.Same(t, original, entries[0].Item)
}

func TestMySQLSeederRunTimes(t *testing.T) {
	app, mock := newMockApp(t, "mysql")
	mock.ExpectQuery(`SELECT name, UNIX_TIMESTAMP\(run_at\) FROM hypercube_seeders WHERE namespace = \?`).
		WithArgs("auth").WillReturnRows(sqlmock.NewRows([]string{"name", "seconds"}).
		AddRow("seed", []byte("1700000001")))
	got, err := app.seederRunTimes(t.Context(), "auth")
	require.NoError(t, err)
	require.Equal(t, map[string]time.Time{"seed": time.Unix(1700000001, 0).UTC()}, got)
	require.NoError(t, mock.ExpectationsWereMet())
}
