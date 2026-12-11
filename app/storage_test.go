package app

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/go-hypercube/go-hypercube/seeder"
	"github.com/go-hypercube/go-hypercube/storage"
	"github.com/stretchr/testify/require"
)

// TestStorageManagerSharedByScopes catches replacement or omission of injected managers.
func TestStorageManagerSharedByScopes(t *testing.T) {
	base, _ := newMockApp(t, "")
	manager, err := storage.NewManager(nil)
	require.NoError(t, err)
	a, err := New(&Options{
		Config: base.config, Database: base.database, DatabaseDialect: base.dialect,
		Cache: base.cache, Queue: base.queue, Logger: base.logger, Storage: manager,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, a.Shutdown(ctx))
	})
	require.Same(t, manager, a.Storage())
	require.Same(t, manager, a.forPlugin(&fakePlugin{name: "files"}).Storage())
	require.Same(t, manager, a.forJob(defaultDispatchJob{}, &queue.Message{Namespace: "files"}, nil).Storage())
	require.Same(t, manager, cmd.NewAppForCmd(&cmd.Options{Storage: manager}).Storage())
	require.Same(t, manager, seeder.NewAppForSeeder(&seeder.Options{Storage: manager}).Storage())
	_, err = base.Storage().Disk(storage.NewDiskKey("uploads"))
	require.ErrorIs(t, err, storage.ErrDiskNotFound)
}

// storageCommand reports the manager received by an executing command.
type storageCommand struct{}

// Name identifies the storage probe command.
func (storageCommand) Name() string { return "storage" }

// Run returns the scoped manager for identity checks.
func (storageCommand) Run(_ context.Context, app *cmd.App) (any, error) {
	return app.Storage(), nil
}

// storageSeeder captures the manager received by an executing seeder.
type storageSeeder struct {
	// manager is populated when Run executes.
	manager *storage.Manager
}

// Name identifies the storage probe seeder.
func (*storageSeeder) Name() string { return "storage" }

// Run retains the scoped manager for identity checks.
func (s *storageSeeder) Run(_ context.Context, app *seeder.App) error {
	s.manager = app.Storage()
	return nil
}

// TestExecutingScopesShareStorage catches missing wiring in command and seeder execution.
func TestExecutingScopesShareStorage(t *testing.T) {
	a, mock := newMockApp(t, "")
	require.NoError(t, a.registerCommandForNamespace("files", storageCommand{}))
	manager, err := a.RunCommand(t.Context(), "files", "storage")
	require.NoError(t, err)
	require.Same(t, a.Storage(), manager)

	s := &storageSeeder{}
	require.NoError(t, a.registerSeederForNamespace("files", s))
	expectSQLiteSeederClaim(mock, "files", "storage")
	mock.ExpectQuery(`SELECT EXISTS`).WithArgs("files", "storage").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec(`INSERT INTO hypercube_seeders`).WithArgs("files", "storage").
		WillReturnResult(sqlmock.NewResult(1, 1))
	expectSeederRelease(mock, "files", "storage")
	require.NoError(t, a.RunSeeder(t.Context(), "files", "storage", false))
	require.Same(t, a.Storage(), s.manager)
	require.NoError(t, mock.ExpectationsWereMet())
}
