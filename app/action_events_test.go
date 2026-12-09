package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/go-hypercube/go-hypercube/seeder"
	"github.com/stretchr/testify/require"
)

// collectEvents owns a typed subscription and its app's cleanup for action tests.
func collectEvents[T any](t *testing.T, a *App, name string) *[]T {
	t.Helper()
	var received []T
	_, err := event.Subscribe[T](a.Events(), event.ListenerOptions{Name: name}, func(_ context.Context, e T) error { received = append(received, e); return nil })
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	return &received
}

// actionDatabase supplies real transaction outcomes for notification assertions.
func actionDatabase(t *testing.T, a *App) {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	a.database = db
	t.Cleanup(func() { _ = db.Close() })
}

// TestCommandEventsPreserveResults verifies execution events omit arbitrary results.
func TestCommandEventsPreserveResults(t *testing.T) {
	a, _ := newMockApp(t, "")
	got := collectEvents[cmd.Event](t, a, "commands")
	cause := errors.New("command failed")
	require.NoError(t, a.RegisterCommand(contextCommand{run: func(context.Context) (any, error) { return "private result", cause }}))
	result, err := a.RunCommand(t.Context(), hostAppNamespace, "context")
	require.Equal(t, "private result", result)
	require.ErrorIs(t, err, cause)
	require.NoError(t, a.Events().Flush(t.Context()))
	require.Len(t, *got, 2)
	require.Equal(t, event.Started, (*got)[0].Status)
	require.Equal(t, event.Failed, (*got)[1].Status)
	require.Equal(t, (*got)[0].ID, (*got)[1].ID)
}

// TestMigrationEventsReportCommittedProgress verifies failures never emit false success.
func TestMigrationEventsReportCommittedProgress(t *testing.T) {
	a, _ := newMockApp(t, "")
	actionDatabase(t, a)
	items := collectEvents[migration.Event](t, a, "migrations")
	batches := collectEvents[migration.BatchEvent](t, a, "batches")
	require.NoError(t, a.RegisterMigration(
		&migration.Migration{MigrationName: "001", Up: []string{"CREATE TABLE example (id INTEGER)"}},
		&migration.Migration{MigrationName: "002", Up: []string{"INVALID SQL"}},
	))
	require.NoError(t, a.Setup(t.Context()))
	require.Error(t, a.MigrateAllUp(t.Context()))
	require.NoError(t, a.Events().Flush(t.Context()))
	require.Len(t, *items, 4)
	require.Equal(t, event.Completed, (*items)[1].Status)
	require.Equal(t, event.Failed, (*items)[3].Status)
	require.Len(t, *batches, 2)
	require.Equal(t, event.Failed, (*batches)[1].Status)
	require.Equal(t, 1, (*batches)[1].Completed)
}

// TestSeederEventsIncludeSkipAndBookkeepingFailure verifies terminal status accuracy.
func TestSeederEventsIncludeSkip(t *testing.T) {
	a, _ := newMockApp(t, "")
	actionDatabase(t, a)
	got := collectEvents[seeder.Event](t, a, "seeders")
	s := &trackingFakeSeeder{name: "001"}
	require.NoError(t, a.RegisterSeeder(s))
	require.NoError(t, a.RunSeeder(t.Context(), hostAppNamespace, "001", false))
	require.NoError(t, a.RunSeeder(t.Context(), hostAppNamespace, "001", false))
	require.NoError(t, a.Events().Flush(t.Context()))
	require.Len(t, *got, 4)
	require.Equal(t, event.Completed, (*got)[1].Status)
	require.Equal(t, event.Skipped, (*got)[3].Status)
	require.Equal(t, 1, s.runs)
}

// TestSeederEventsIncludeBookkeepingFailure verifies success is withheld after callback effects.
func TestSeederEventsIncludeBookkeepingFailure(t *testing.T) {
	a, _ := newMockApp(t, "")
	actionDatabase(t, a)
	got := collectEvents[seeder.Event](t, a, "seeders")
	require.NoError(t, a.RegisterSeeder(contextSeeder{run: func(ctx context.Context) error {
		_, err := a.database.ExecContext(ctx, "DROP TABLE hypercube_seeders")
		return err
	}}))
	require.ErrorContains(t, a.RunSeeder(t.Context(), hostAppNamespace, "context", false), "claim retained")
	require.NoError(t, a.Events().Flush(t.Context()))
	require.Len(t, *got, 2)
	require.Equal(t, event.Failed, (*got)[1].Status)
}

// TestMigrationRollbackEvents verifies committed reverts and batch counts.
func TestMigrationRollbackEvents(t *testing.T) {
	a, _ := newMockApp(t, "")
	actionDatabase(t, a)
	items := collectEvents[migration.Event](t, a, "migrations")
	batches := collectEvents[migration.BatchEvent](t, a, "batches")
	require.NoError(t, a.RegisterMigration(&migration.Migration{MigrationName: "001", Up: []string{"CREATE TABLE example (id INTEGER)"}, Down: []string{"DROP TABLE example"}}))
	require.NoError(t, a.RunMigrationsUpTo(t.Context(), hostAppNamespace, "001"))
	require.NoError(t, a.RollbackSteps(t.Context(), hostAppNamespace, 1))
	require.NoError(t, a.Events().Flush(t.Context()))
	require.Len(t, *items, 4)
	require.Equal(t, "down", (*items)[3].Direction)
	require.Equal(t, event.Completed, (*items)[3].Status)
	require.Len(t, *batches, 4)
	require.Equal(t, 1, (*batches)[3].Completed)
}

// TestCommandPanicEventsPreservePanic verifies observation cannot swallow operation panics.
func TestCommandPanicEventsPreservePanic(t *testing.T) {
	a, _ := newMockApp(t, "")
	got := collectEvents[cmd.Event](t, a, "commands")
	require.NoError(t, a.RegisterCommand(contextCommand{run: func(context.Context) (any, error) { panic("command panic") }}))
	require.PanicsWithValue(t, "command panic", func() { _, _ = a.RunCommand(t.Context(), hostAppNamespace, "context") })
	require.NoError(t, a.Events().Flush(t.Context()))
	require.Len(t, *got, 2)
	require.Equal(t, event.Failed, (*got)[1].Status)
}

// TestMigrationObserverStartsIndependentBatch prevents internal progress from leaking
// through callback contexts into a new migration invocation.
func TestMigrationObserverStartsIndependentBatch(t *testing.T) {
	a, _ := newMockApp(t, "")
	actionDatabase(t, a)
	batches := collectEvents[migration.BatchEvent](t, a, "batches")
	_, err := event.Subscribe[migration.Event](a.Events(), event.ListenerOptions{Name: "followup"}, func(ctx context.Context, e migration.Event) error {
		if e.Status == event.Completed {
			return a.RunMigrationsUpTo(ctx, hostAppNamespace, "001")
		}
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, a.RegisterMigration(&migration.Migration{MigrationName: "001", Up: []string{"CREATE TABLE example (id INTEGER)"}}))
	require.NoError(t, a.RunMigrationsUpTo(t.Context(), hostAppNamespace, "001"))
	require.NoError(t, a.Events().Flush(t.Context()))
	require.NoError(t, a.Events().Flush(t.Context()))
	require.Len(t, *batches, 4)
}

// TestMigrationErrorsDoNotExposeSQL verifies statement text stays in caller errors,
// not migration notifications or errors propagated through other action publishers.
func TestMigrationErrorsDoNotExposeSQL(t *testing.T) {
	a, _ := newMockApp(t, "")
	actionDatabase(t, a)
	var notifications []event.Envelope
	_, err := a.Events().Observe(event.ListenerOptions{Name: "safe-errors"}, func(_ context.Context, e event.Envelope) error {
		notifications = append(notifications, e)
		return nil
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	statement := "INSERT INTO missing_table VALUES ('private-migration-literal')"
	require.NoError(t, a.RegisterMigration(&migration.Migration{MigrationName: "001", Up: []string{statement}}))
	require.NoError(t, a.RegisterCommand(contextCommand{run: func(ctx context.Context) (any, error) {
		return nil, a.RunMigrationsUpTo(ctx, hostAppNamespace, "001")
	}}))
	_, err = a.RunCommand(t.Context(), hostAppNamespace, "context")
	require.ErrorContains(t, err, statement)
	require.NoError(t, a.Events().Flush(t.Context()))
	encoded, err := json.Marshal(notifications)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "private-migration-literal")
	require.NotContains(t, string(encoded), "INSERT INTO")
}
