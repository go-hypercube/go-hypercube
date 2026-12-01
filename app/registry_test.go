package app

import (
	"sync"
	"testing"

	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/seeder"
	"github.com/stretchr/testify/require"
)

func TestConcurrentRegistrationAndExecution(t *testing.T) {
	a, _ := newMockApp(t, "")
	require.NoError(t, a.RegisterJob(defaultDispatchJob{}))
	require.NoError(t, a.RegisterCommand(&fakeCommand{name: "run"}))
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		for range 1000 {
			if err := a.RegisterJob(defaultDispatchJob{}); err != nil {
				t.Error(err)
				return
			}
			if err := a.RegisterCommand(&fakeCommand{name: "run"}); err != nil {
				t.Error(err)
				return
			}
		}
	})
	wg.Go(func() {
		<-start
		for range 1000 {
			if err := a.Dispatch(t.Context(), "send-email", nil, job.DispatchConfig{}); err != nil {
				t.Error(err)
				return
			}
			if _, err := a.RunCommand(t.Context(), hostAppNamespace, "run"); err != nil {
				t.Error(err)
				return
			}
		}
	})
	close(start)
	wg.Wait()
}

func TestRegistrationValidationIsAtomic(t *testing.T) {
	a, _ := newMockApp(t, "postgres")
	var nilPlugin *fakePlugin
	require.ErrorIs(t, a.UsePlugin(&fakePlugin{name: "valid"}, nilPlugin), ErrNilRegistration)
	require.Empty(t, a.Plugins())
	require.ErrorIs(t, a.RegisterMigration(&migration.Migration{MigrationName: "valid"}, nil), ErrNilRegistration)
	require.Empty(t, a.Migrations())
	var nilCommand *fakeCommand
	require.ErrorIs(t, a.RegisterCommand(&fakeCommand{name: "valid"}, nilCommand), ErrNilRegistration)
	require.Empty(t, a.cmds)
	var nilSeeder *trackingFakeSeeder
	require.ErrorIs(t, a.RegisterSeeder(&trackingFakeSeeder{name: "valid"}, nilSeeder), ErrNilRegistration)
	require.Empty(t, a.Seeders())
	require.ErrorIs(t, a.RegisterMigration(&migration.Migration{}), ErrEmptyRegistrationName)
	require.ErrorIs(t, a.RegisterCommand(&fakeCommand{}), ErrEmptyRegistrationName)
	require.ErrorIs(t, a.RegisterSeeder(&trackingFakeSeeder{}), ErrEmptyRegistrationName)
}

func TestDuplicatePluginDependencyRejected(t *testing.T) {
	a, _ := newMockApp(t, "postgres")
	err := a.UsePlugin(&fakePlugin{name: "provider", version: "v1.0.0"}, &fakePlugin{name: "consumer", deps: []plugin.DependencyDesc{{ID: "provider"}, {ID: "provider", Version: "v2.0.0"}}})
	require.ErrorIs(t, err, ErrDuplicateDependency)
	require.Empty(t, a.Plugins())
}

func TestRegistrySnapshotsAndMigrationCopies(t *testing.T) {
	a, _ := newMockApp(t, "postgres")
	input := &migration.Migration{MigrationName: "001", Up: []string{"SELECT 1"}, Down: []string{"SELECT 2"}}
	require.NoError(t, a.RegisterMigration(input))
	input.Up[0] = "changed input"
	snapshot := a.Migrations()
	snapshot[0].Namespace = "changed"
	snapshot[0].Item.Up[0] = "changed output"
	snapshot[0].Item.Down[0] = "changed down"
	got := a.Migrations()
	require.Equal(t, "owner", got[0].Namespace)
	require.Equal(t, []string{"SELECT 1"}, got[0].Item.Up)
	require.Equal(t, []string{"SELECT 2"}, got[0].Item.Down)
	require.NoError(t, a.UsePlugin(&fakePlugin{name: "original"}))
	plugins := a.Plugins()
	plugins[0] = nil
	require.Equal(t, "original", a.Plugins()[0].Name())
	require.NoError(t, a.RegisterJob(defaultDispatchJob{}))
	jobs := a.Jobs()
	jobs[0].Namespace = "changed"
	jobs[0].Item = nil
	require.Equal(t, "owner", a.Jobs()[0].Namespace)
	require.NotNil(t, a.Jobs()[0].Item)
	require.NoError(t, a.RegisterSeeder(&trackingFakeSeeder{name: "seed"}))
	seeders := a.Seeders()
	seeders[0].Item = nil
	require.NotNil(t, a.Seeders()[0].Item)
}

func TestRegistrationFrozenAfterSetup(t *testing.T) {
	a, _ := newMockApp(t, "postgres")
	require.NoError(t, a.Setup(t.Context()))
	require.ErrorIs(t, a.UsePlugin(&fakePlugin{name: "p"}), ErrRegistryFrozen)
	require.ErrorIs(t, a.RegisterMigration(&migration.Migration{MigrationName: "001"}), ErrRegistryFrozen)
	require.ErrorIs(t, a.RegisterCommand(cmd.Command(&fakeCommand{name: "c"})), ErrRegistryFrozen)
	require.ErrorIs(t, a.RegisterSeeder(seeder.Seeder(&trackingFakeSeeder{name: "s"})), ErrRegistryFrozen)
	require.ErrorIs(t, a.RegisterJob(job.Job(defaultDispatchJob{})), ErrRegistryFrozen)
}
