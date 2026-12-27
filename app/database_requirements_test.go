package app

import (
	"context"
	"embed"
	"testing"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/seeder"
	"github.com/stretchr/testify/require"
)

// sqlRequirementPlugin records callback entry and optional SQL registrations.
type sqlRequirementPlugin struct {
	fakePlugin
	// calls records lifecycle callbacks in order.
	calls *[]string
	// registration contains this plugin's selected features.
	registration *plugin.Registration
}

// Register records entry before returning the selected registrations.
func (p *sqlRequirementPlugin) Register(_ context.Context, _ *plugin.App) (*plugin.Registration, error) {
	*p.calls = append(*p.calls, "register:"+p.name)
	return p.registration, nil
}

// Boot records successful startup.
func (p *sqlRequirementPlugin) Boot(_ context.Context, _ *plugin.App) error {
	*p.calls = append(*p.calls, "boot:"+p.name)
	return nil
}

// Shutdown records resource cleanup.
func (p *sqlRequirementPlugin) Shutdown(_ context.Context, _ *plugin.App) error {
	*p.calls = append(*p.calls, "shutdown:"+p.name)
	return nil
}

// declaringSQLPlugin declares whether it needs shared SQL before callbacks run.
type declaringSQLPlugin struct {
	sqlRequirementPlugin
	// required selects the SQL dependency.
	required bool
}

// RequiresDatabase is a pure declaration of shared SQL use.
func (p *declaringSQLPlugin) RequiresDatabase() bool { return p.required }

// TestSQLFreePluginRequirements checks preflight and terminal failure identity.
func TestSQLFreePluginRequirements(t *testing.T) {
	for _, required := range []bool{false, true} {
		t.Run(map[bool]string{false: "optional", true: "required"}[required], func(t *testing.T) {
			a := newSQLFreeApp(t)
			var calls []string
			p := &declaringSQLPlugin{sqlRequirementPlugin: sqlRequirementPlugin{fakePlugin: fakePlugin{name: "catalog"}, calls: &calls, registration: &plugin.Registration{}}, required: required}
			require.NoError(t, a.UsePlugin(p))
			err := a.Setup(t.Context())
			if required {
				require.ErrorIs(t, err, database.ErrDatabaseRequired)
				require.ErrorContains(t, err, "catalog")
				require.Empty(t, calls)
				require.ErrorIs(t, a.Boot(t.Context()), ErrStartupFailed)
				require.ErrorIs(t, a.Setup(t.Context()), database.ErrDatabaseRequired)
			} else {
				require.NoError(t, err)
				require.NoError(t, a.Boot(t.Context()))
			}
		})
	}
	a, _ := newMockApp(t, string(database.SQLite))
	var calls []string
	require.NoError(t, a.UsePlugin(&declaringSQLPlugin{sqlRequirementPlugin: sqlRequirementPlugin{fakePlugin: fakePlugin{name: "sql"}, calls: &calls, registration: &plugin.Registration{}}, required: true}))
	require.NoError(t, a.Setup(t.Context()))
	require.NoError(t, a.Boot(t.Context()))
	require.NoError(t, a.Shutdown(t.Context()))
}

// TestSQLFreeRegistration checks early, atomic feature selection and error precedence.
func TestSQLFreeRegistration(t *testing.T) {
	a := newSQLFreeApp(t)
	require.NoError(t, a.RegisterMigration())
	require.NoError(t, a.RegisterSeeder())
	require.ErrorIs(t, a.RegisterMigration(&migration.Migration{MigrationName: "001"}), database.ErrDatabaseRequired)
	require.ErrorIs(t, a.RegisterSeeder(&trackingFakeSeeder{name: "seed"}), database.ErrDatabaseRequired)
	require.Empty(t, a.Migrations())
	require.Empty(t, a.Seeders())
	require.ErrorIs(t, a.RegisterMigrationFromFs(embed.FS{}), database.ErrDatabaseRequired)
	require.NoError(t, a.Setup(t.Context()))
	require.ErrorIs(t, a.RegisterMigration(&migration.Migration{MigrationName: "001"}), ErrRegistryFrozen)
	require.ErrorIs(t, a.RegisterMigrationFromFs(embed.FS{}), ErrRegistryFrozen)
	require.NoError(t, a.Shutdown(t.Context()))
	require.ErrorIs(t, a.RegisterSeeder(&trackingFakeSeeder{name: "seed"}), ErrShutdown)
}

// TestSQLFreePluginRegistrationCleanup verifies cleanup includes entered registration.
func TestSQLFreePluginRegistrationCleanup(t *testing.T) {
	for name, r := range map[string]*plugin.Registration{"migration": {Migrations: []*migration.Migration{{MigrationName: "001"}}}, "seeder": {Seeders: []seeder.Seeder{&trackingFakeSeeder{name: "seed"}}}, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			a := newSQLFreeApp(t)
			var calls []string
			first := &sqlRequirementPlugin{fakePlugin: fakePlugin{name: "first"}, calls: &calls, registration: &plugin.Registration{}}
			second := &sqlRequirementPlugin{fakePlugin: fakePlugin{name: "second", deps: []plugin.DependencyDesc{{ID: "first"}}}, calls: &calls, registration: r}
			require.NoError(t, a.UsePlugin(second, first))
			err := a.Setup(t.Context())
			if name == "empty" {
				require.NoError(t, err)
				require.NoError(t, a.Boot(t.Context()))
			} else {
				require.ErrorIs(t, err, database.ErrDatabaseRequired)
				require.ErrorContains(t, err, "second")
				require.Equal(t, []string{"register:first", "register:second", "shutdown:second", "shutdown:first"}, calls)
				require.ErrorIs(t, a.Boot(t.Context()), ErrStartupFailed)
			}
			before := len(calls)
			require.NoError(t, a.Shutdown(t.Context()))
			if name != "empty" {
				require.Len(t, calls, before)
			}
		})
	}
}

// checkingSQLPlugin detects its shared SQL dependency inside a lifecycle callback.
type checkingSQLPlugin struct {
	// sqlRequirementPlugin supplies identity, selected features, and cleanup recording.
	sqlRequirementPlugin
	// checkDuringBoot defers dependency validation until Boot when true.
	checkDuringBoot bool
}

// Register checks the plugin-scoped database during setup unless deferred to Boot.
func (p *checkingSQLPlugin) Register(ctx context.Context, scope *plugin.App) (*plugin.Registration, error) {
	registration, err := p.sqlRequirementPlugin.Register(ctx, scope)
	if err != nil {
		return nil, err
	}
	if !p.checkDuringBoot && scope.DB == nil {
		return nil, database.ErrDatabaseRequired
	}
	return registration, nil
}

// Boot checks the plugin-scoped database after setup has completed.
func (p *checkingSQLPlugin) Boot(ctx context.Context, scope *plugin.App) error {
	if err := p.sqlRequirementPlugin.Boot(ctx, scope); err != nil {
		return err
	}
	if scope.DB == nil {
		return database.ErrDatabaseRequired
	}
	return nil
}

// TestPluginDatabaseErrorDuringLifecycle preserves plugin-returned errors and cleanup.
func TestPluginDatabaseErrorDuringLifecycle(t *testing.T) {
	for _, boot := range []bool{false, true} {
		t.Run(map[bool]string{false: "setup", true: "boot"}[boot], func(t *testing.T) {
			a := newSQLFreeApp(t)
			var calls []string
			p := &checkingSQLPlugin{sqlRequirementPlugin: sqlRequirementPlugin{fakePlugin: fakePlugin{name: "checking-sql"}, calls: &calls, registration: &plugin.Registration{}}, checkDuringBoot: boot}
			require.NoError(t, a.UsePlugin(p))
			err := a.Setup(t.Context())
			if boot {
				require.NoError(t, err)
				err = a.Boot(t.Context())
			}
			require.ErrorIs(t, err, database.ErrDatabaseRequired)
			require.ErrorContains(t, err, "checking-sql")
			expected := []string{"register:checking-sql"}
			if boot {
				expected = append(expected, "boot:checking-sql")
			}
			expected = append(expected, "shutdown:checking-sql")
			require.Equal(t, expected, calls)
			require.ErrorIs(t, a.Setup(t.Context()), ErrStartupFailed)
			require.ErrorIs(t, a.Boot(t.Context()), database.ErrDatabaseRequired)
			require.ErrorIs(t, a.MigrateAllUp(t.Context()), database.ErrDatabaseRequired)
			require.NoError(t, a.Shutdown(t.Context()))
			require.Equal(t, expected, calls)
		})
	}
}
