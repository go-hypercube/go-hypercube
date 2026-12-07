package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/migration"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSQLHistory reuses history and coordination scenarios without assuming
// transactional DDL (MySQL commits DDL implicitly).
func TestSQLHistory(t *testing.T) {
	for _, tc := range []struct {
		env, driver string
		dialect     database.Dialect
	}{
		{"AUTH_TEST_POSTGRES_DSN", "pgx", database.Postgres},
		{"AUTH_TEST_MYSQL_DSN", "mysql", database.MySQL},
	} {
		t.Run(tc.env, func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if dsn == "" {
				t.Skip("set " + tc.env + " for live integration")
			}
			open := func() *sql.DB {
				t.Helper()
				db, err := sql.Open(tc.driver, dsn)
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, db.Close()) })
				db.SetMaxOpenConns(1)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				require.NoError(t, db.PingContext(ctx), tc.env+" readiness")
				return db
			}
			first, other := open(), open()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			tables := []string{"hypercube_migrations", "hypercube_seeders", "hypercube_seeder_claims"}
			// Inspect catalogs rather than treating arbitrary SELECT failures as absence.
			// Refuse all existing framework history before registering any cleanup.
			for _, table := range tables {
				query := "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?"
				if tc.dialect == database.Postgres {
					query = "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = $1"
				}
				var count int
				require.NoError(t, first.QueryRowContext(ctx, query, table).Scan(&count))
				require.Zero(t, count, table+" already exists; use a dedicated database without framework history")
			}
			t.Cleanup(func() {
				cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
				defer stop()
				for _, table := range tables {
					_, err := first.ExecContext(cleanup, "DROP TABLE IF EXISTS "+table)
					require.NoError(t, err)
				}
			})
			t.Run("migration-history", func(t *testing.T) { testMigrationRollbackHistory(t, first, tc.dialect) })
			t.Run("seeder-claims", func(t *testing.T) { testSeederClaims(t, first, other, tc.dialect) })
		})
	}
}

// testMigrationRollbackHistory checks rollback selections against persisted history.
func testMigrationRollbackHistory(t *testing.T, db *sql.DB, dialect database.Dialect) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	prefix := "hc_history_" + strings.ToLower(rand.Text())
	tables := []string{prefix + "_one", prefix + "_two", prefix + "_three"}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, table := range tables {
			_, err := db.ExecContext(cleanup, "DROP TABLE IF EXISTS "+table)
			require.NoError(t, err)
		}
	})
	m := func(name, table string) *migration.Migration {
		return &migration.Migration{
			MigrationName: name,
			Up:            []string{"CREATE TABLE " + table + " (id INT)"},
			Down:          []string{"DROP TABLE " + table},
		}
	}
	one := m("001", tables[0])
	two := m("002", tables[1])
	three := m("003", tables[2])
	older := &App{database: db, dialect: dialect}
	require.NoError(t, older.RegisterMigration(one, three))
	require.NoError(t, older.Setup(ctx))
	history := func(app *App, want ...string) {
		t.Helper()
		entries, err := app.AppliedMigrations(ctx)
		require.NoError(t, err)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name)
		}
		require.ElementsMatch(t, want, names)
	}
	history(older)
	require.NoError(t, older.MigrateAllUp(ctx))

	current := &App{database: db, dialect: dialect}
	require.NoError(t, current.RegisterMigration(one, two, three))
	require.NoError(t, current.Setup(ctx))
	require.ErrorContains(t, current.RunMigrationsDownTo(ctx, hostAppNamespace, "002"), "not applied")
	history(current, "001", "003")
	require.NoError(t, current.MigrateAllUp(ctx))

	require.ErrorContains(t, older.MigrateAllDown(ctx), "not registered")
	require.ErrorContains(t, older.RunMigrationsDownTo(ctx, hostAppNamespace, "001"), "not registered")
	history(current, "001", "002", "003")
	for _, table := range tables {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count))
	}

	require.NoError(t, current.RunMigrationsDownTo(ctx, hostAppNamespace, "002"))
	history(current, "001", "002")
	require.NoError(t, current.MigrateAllDown(ctx))
	history(current)
}

// testSeederClaims checks cross-pool exclusion and failure-preserving forced reruns.
func testSeederClaims(t *testing.T, firstDB, otherDB *sql.DB, dialect database.Dialect) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	first := &App{database: firstDB, dialect: dialect, logger: slog.Default()}
	other := &App{database: otherDB, dialect: dialect, logger: slog.Default()}
	started, proceed := make(chan struct{}), make(chan struct{})
	require.NoError(t, first.RegisterSeeder(contextSeeder{run: func(ctx context.Context) error {
		// The callback must be able to borrow the only connection in its pool.
		var value int
		if err := firstDB.QueryRowContext(ctx, "SELECT 1").Scan(&value); err != nil {
			return err
		}
		close(started)
		select {
		case <-proceed:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}))
	original, replacement := &trackingFakeSeeder{name: "later"}, &trackingFakeSeeder{name: "later"}
	require.NoError(t, first.RegisterSeeder(original))
	competitor := &trackingFakeSeeder{name: "context"}
	require.NoError(t, other.RegisterSeeder(competitor))
	var runErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		runErr = first.RunSeedersForNamespace(ctx, hostAppNamespace, false)
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-started:
	case <-done:
		t.Fatalf("batch ended before first callback: %v", runErr)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	require.ErrorIs(t, other.RunSeeder(ctx, hostAppNamespace, "context", false), ErrSeederRunning)
	require.ErrorIs(t, other.RunSeeder(ctx, hostAppNamespace, "context", true), ErrSeederRunning)
	require.Zero(t, competitor.runs)
	require.NoError(t, first.RegisterSeeder(replacement))
	close(proceed)
	<-done
	require.NoError(t, runErr)
	require.Equal(t, 1, original.runs)
	require.Zero(t, replacement.runs)

	state, err := other.SeederState(ctx)
	require.NoError(t, err)
	require.Len(t, state, 1)
	require.Zero(t, state[0].Pending)
	before := state[0].Statuses[0].RanAt
	require.NotNil(t, before)
	competitor.failErr = assert.AnError
	require.ErrorIs(t, other.RunSeeder(ctx, hostAppNamespace, "context", true), assert.AnError)
	require.NoError(t, other.RunSeeder(ctx, hostAppNamespace, "context", false))
	require.Equal(t, 1, competitor.runs)
	state, err = other.SeederState(ctx)
	require.NoError(t, err)
	require.Equal(t, before, state[0].Statuses[0].RanAt)
	competitor.failErr = nil
	require.NoError(t, other.RunSeeder(ctx, hostAppNamespace, "context", true))
	require.Equal(t, 2, competitor.runs)
}
