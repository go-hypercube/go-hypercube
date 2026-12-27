package app

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/session"
	"github.com/stretchr/testify/require"
)

// sqlFreeScopePlugin inspects dependency propagation through startup scopes.
type sqlFreeScopePlugin struct {
	fakePlugin
	// t owns assertions in synchronous lifecycle callbacks.
	t *testing.T
}

// Register asserts no SQL was fabricated for a plugin scope.
func (p *sqlFreeScopePlugin) Register(_ context.Context, a *plugin.App) (*plugin.Registration, error) {
	require.Nil(p.t, a.DB)
	require.Empty(p.t, a.Dialect)
	return &plugin.Registration{}, nil
}

// Boot checks dependency propagation after registration completes.
func (p *sqlFreeScopePlugin) Boot(_ context.Context, a *plugin.App) error {
	require.Nil(p.t, a.DB)
	require.Empty(p.t, a.Dialect)
	return nil
}

// sqlFreeCommand checks command dependencies and returns a deterministic result.
type sqlFreeCommand struct {
	// t owns assertions during synchronous command execution.
	t *testing.T
}

// Name identifies the test command.
func (sqlFreeCommand) Name() string { return "check" }

// Run inspects SQL-free command dependencies.
func (c sqlFreeCommand) Run(_ context.Context, a *cmd.App) (any, error) {
	require.Nil(c.t, a.DB)
	require.Empty(c.t, a.Dialect)
	return "ok", nil
}

// TestSQLFreeScopesAndExecution covers plugin, command, and real worker execution.
func TestSQLFreeScopesAndExecution(t *testing.T) {
	a := newSQLFreeApp(t)
	require.NoError(t, a.UsePlugin(&sqlFreeScopePlugin{fakePlugin: fakePlugin{name: "stateless"}, t: t}))
	require.NoError(t, a.RegisterCommand(sqlFreeCommand{t: t}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	q := &workerQueue{stop: cancel}
	a.queue = q
	var jobScope *job.App
	require.NoError(t, a.RegisterJob(&workerJob{name: "check", handle: func(_ context.Context, scope *job.App, _ []byte) error {
		jobScope = scope
		return nil
	}}))
	require.NoError(t, a.Setup(ctx))
	require.NoError(t, a.Boot(ctx))
	result, err := a.RunCommand(ctx, hostAppNamespace, "check")
	require.NoError(t, err)
	require.Equal(t, "ok", result)
	require.NoError(t, a.Dispatch(ctx, "check", nil, job.DispatchConfig{}))
	require.NoError(t, a.Worker(ctx, WorkerOptions{QueueName: "default", Concurrency: 1}))
	require.NotNil(t, jobScope)
	require.Nil(t, jobScope.DB)
	require.Empty(t, jobScope.Dialect)
	require.Len(t, q.acked, 1)
}

// TestSQLFreeIndependentSessionDatabase keeps provider-owned connections independent.
func TestSQLFreeIndependentSessionDatabase(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	store, err := session.NewSQLStore(db, database.SQLite)
	require.NoError(t, err)
	provider, err := session.New(session.Options{Store: store})
	require.NoError(t, err)
	a := newSQLFreeApp(t, func(o *Options) { o.Sessions = provider })
	require.Nil(t, a.DB())
	require.NoError(t, a.Setup(t.Context()))
	require.NoError(t, a.Boot(t.Context()))
	require.NoError(t, a.Shutdown(t.Context()))
	require.NoError(t, mock.ExpectationsWereMet())
}
