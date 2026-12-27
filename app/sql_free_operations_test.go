package app

import (
	"context"
	"testing"

	"github.com/go-hypercube/go-hypercube/database"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/stretchr/testify/require"
)

// sqlOperations adapts public SQL APIs to a uniform error assertion.
func sqlOperations(a *App) map[string]func(context.Context) error {
	return map[string]func(context.Context) error{
		"up":     func(c context.Context) error { return a.RunMigrationsUpTo(c, "owner", "001") },
		"down":   func(c context.Context) error { return a.RunMigrationsDownTo(c, "owner", "") },
		"all up": a.MigrateAllUp, "all down": a.MigrateAllDown,
		"rollback": func(c context.Context) error { return a.RollbackSteps(c, "owner", 1) },
		"migration state": func(c context.Context) error {
			v, e := a.MigrationState(c)
			if e != nil && v != nil {
				panic("result with error")
			}
			return e
		},
		"applied": func(c context.Context) error {
			v, e := a.AppliedMigrations(c)
			if e != nil && v != nil {
				panic("result with error")
			}
			return e
		},
		"seeder":            func(c context.Context) error { return a.RunSeeder(c, "owner", "seed", false) },
		"namespace seeders": func(c context.Context) error { return a.RunSeedersForNamespace(c, "owner", false) },
		"seed all":          func(c context.Context) error { return a.SeedAll(c, false) },
		"seeder state": func(c context.Context) error {
			v, e := a.SeederState(c)
			if e != nil && v != nil {
				panic("result with error")
			}
			return e
		},
	}
}

// TestSQLFreeSQLOperations rejects even empty SQL operations rather than hiding configuration errors.
func TestSQLFreeSQLOperations(t *testing.T) {
	a := newSQLFreeApp(t)
	require.NoError(t, a.Setup(t.Context()))
	for name, run := range sqlOperations(a) {
		t.Run(name, func(t *testing.T) { require.ErrorIs(t, run(t.Context()), database.ErrDatabaseRequired) })
	}
}

// TestSQLFreeOperationPrecedence preserves lifecycle checks and documented no-ops.
func TestSQLFreeOperationPrecedence(t *testing.T) {
	a := newSQLFreeApp(t)
	for _, run := range []func(context.Context) error{a.MigrateAllUp, a.MigrateAllDown, func(c context.Context) error { _, e := a.MigrationState(c); return e }, func(c context.Context) error { return a.SeedAll(c, false) }} {
		require.ErrorContains(t, run(t.Context()), "before")
	}
	require.NoError(t, a.RollbackSteps(t.Context(), "owner", 0))
	require.NoError(t, a.RollbackSteps(t.Context(), "owner", -1))
	require.Empty(t, a.Migrations())
	require.Empty(t, a.Seeders())
	require.NoError(t, a.Shutdown(t.Context()))
	for name, run := range sqlOperations(a) {
		t.Run(name, func(t *testing.T) { require.ErrorIs(t, run(t.Context()), ErrShutdown) })
	}
}

// TestSQLFreeRejectedMigrationObservation records batch failure without item execution.
func TestSQLFreeRejectedMigrationObservation(t *testing.T) {
	a := newSQLFreeApp(t)
	require.NoError(t, a.Setup(t.Context()))
	var batches []migration.BatchEvent
	var items []migration.Event
	_, err := event.Subscribe[migration.BatchEvent](a.Events(), event.ListenerOptions{Name: "batches"}, func(_ context.Context, e migration.BatchEvent) error { batches = append(batches, e); return nil })
	require.NoError(t, err)
	_, err = event.Subscribe[migration.Event](a.Events(), event.ListenerOptions{Name: "items"}, func(_ context.Context, e migration.Event) error { items = append(items, e); return nil })
	require.NoError(t, err)
	require.ErrorIs(t, a.MigrateAllUp(t.Context()), database.ErrDatabaseRequired)
	require.NoError(t, a.Events().Flush(t.Context()))
	require.Len(t, batches, 2)
	require.Equal(t, event.Started, batches[0].Status)
	require.Equal(t, event.Failed, batches[1].Status)
	require.NotEmpty(t, batches[1].Error)
	require.Empty(t, items)
}
