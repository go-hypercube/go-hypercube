package app

import (
	"context"
	"log/slog"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/go-hypercube/go-hypercube/seeder"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	memoryqueue "github.com/go-hypercube/hypercube-queue-memory"
	"github.com/stretchr/testify/require"
)

// fakePlugin is a minimal plugin.Plugin used across tests. It supports
// a version and a list of dependencies so it can exercise UsePlugin,
// initPlugins, checkPluginDependencies, and SortPluginsByIdOrder.
type fakePlugin struct {
	name    string
	version string
	deps    []plugin.DependencyDesc
}

func (p *fakePlugin) Name() string                          { return p.name }
func (p *fakePlugin) Version() string                       { return p.version }
func (p *fakePlugin) Dependencies() []plugin.DependencyDesc { return p.deps }
func (p *fakePlugin) Register(ctx context.Context, _ *plugin.App) (*plugin.Registration, error) {
	return &plugin.Registration{}, nil
}
func (p *fakePlugin) Boot(ctx context.Context, _ *plugin.App) error { return nil }

// newMockApp returns an *App wired to a sqlmock database, plus the mock
// controller for setting expectations. An empty driverName selects SQLite;
// explicit dialect names and constructor dependency overrides are also accepted.
func newMockApp(t *testing.T, driverName string, configure ...func(*Options)) (*App, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	dialect := database.Dialect(driverName)
	if driverName == "" {
		dialect = database.SQLite
	}
	options := &Options{
		Config:          newFakeConfig(map[string]string{"DB_DRIVER": driverName}),
		Logger:          slog.Default(),
		Database:        db,
		DatabaseDialect: dialect,
		Cache:           memorycache.New(),
		Queue:           memoryqueue.New(),
	}
	for _, apply := range configure {
		apply(options)
	}
	app, err := New(options)
	require.NoError(t, err)
	return app, mock
}

// fakeConfig is a minimal config.Config implementation for tests that
// only need to control DB_DRIVER (or another single key).
type fakeConfig struct {
	values map[string]string
}

// newFakeConfig returns a test configuration backed by kv.
func newFakeConfig(kv map[string]string) *fakeConfig {
	return &fakeConfig{values: kv}
}

func (c *fakeConfig) ReadString(key string) string          { return c.values[key] }
func (c *fakeConfig) ReadInt(key string) (int64, error)     { return 0, nil }
func (c *fakeConfig) ReadFloat(key string) (float64, error) { return 0, nil }

// fakeCommand is a minimal cmd.Command for testing registration.
type fakeCommand struct {
	name string
}

func (c *fakeCommand) Name() string                                     { return c.name }
func (c *fakeCommand) Run(ctx context.Context, _ *cmd.App) (any, error) { return nil, nil }

func (c *fakeConfig) Lookup(key string) (string, bool) { v, ok := c.values[key]; return v, ok }

func TestNewRejectsNilOptions(t *testing.T) {
	app, err := New(nil)
	require.Error(t, err)
	require.Nil(t, app)
}

func TestScopedDatabaseDialects(t *testing.T) {
	for _, dialect := range []database.Dialect{database.Postgres, database.MySQL, database.SQLite} {
		a, _ := newMockApp(t, string(dialect))
		require.Equal(t, dialect, a.forPlugin(&fakePlugin{name: "dialect"}).Dialect)
		require.Equal(t, dialect, a.forJob(defaultDispatchJob{}, &queue.Message{Namespace: "owner", JobName: "send-email"}, nil).Dialect)
		require.Equal(t, dialect, cmd.NewAppForCmd(&cmd.Options{Database: a.DB(), DatabaseDialect: a.Dialect()}).Dialect)
		require.Equal(t, dialect, seeder.NewAppForSeeder(&seeder.Options{Database: a.DB(), DatabaseDialect: a.Dialect()}).Dialect)
	}
}
