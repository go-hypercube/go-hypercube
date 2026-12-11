package app

import (
	"context"
	"testing"
	"time"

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
	require.Same(t, manager, Resolve[*storage.Manager](a))
	require.Same(t, manager, a.forPlugin(&fakePlugin{name: "files"}).Storage())
	require.Same(t, manager, a.forJob(defaultDispatchJob{}, &queue.Message{Namespace: "files"}, nil).Storage())
	require.Same(t, manager, cmd.NewAppForCmd(&cmd.Options{Container: a.services}).Storage())
	require.Same(t, manager, seeder.NewAppForSeeder(&seeder.Options{Container: a.services}).Storage())
	_, err = base.Storage().Disk(storage.NewDiskKey("uploads"))
	require.ErrorIs(t, err, storage.ErrDiskNotFound)
}
