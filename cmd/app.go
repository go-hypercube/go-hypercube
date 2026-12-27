package cmd

import (
	"database/sql"
	"log/slog"
	"slices"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/container"
	"github.com/go-hypercube/go-hypercube/storage"
)

// App supplies shared dependencies for an executing command.
type App struct {
	cmd Command
	// args is a detached argument snapshot for this invocation.
	args []string

	// DB is the caller-owned shared SQL connection; it may be nil in SQL-free scopes.
	DB *sql.DB
	// Dialect is empty when the shared SQL connection is absent.
	Dialect database.Dialect
	// Cache is optional and caller-owned; nil stays nil in execution scopes.
	Cache cache.Cache

	Logger *slog.Logger

	// Events shares the application bus under this execution scope's namespace.
	Events *event.Client

	// storage is the host application's shared disk manager.
	storage *storage.Manager

	container *container.ServiceContainer
}

// Options supplies the host application's dependencies for a command scope.
type Options struct {
	// Args contains arguments for this invocation, copied by construction.
	Args []string
	// Storage supplies the host application's disk manager; drivers remain caller-owned.
	Storage *storage.Manager
	// Events is the application-owned notification client.
	Events *event.Client
	// DatabaseDialect is empty when Database is nil.
	DatabaseDialect database.Dialect
	Cmd             Command
	// Database is the optional, caller-owned shared SQL connection.
	Database *sql.DB
	// Cache is optional and caller-owned; nil stays nil in execution scopes.
	Cache     cache.Cache
	Logger    *slog.Logger
	Container *container.ServiceContainer
}

// NewAppForCmd copies supplied dependencies without creating defaults.
func NewAppForCmd(op *Options) *App {
	return &App{
		args:      slices.Clone(op.Args),
		Dialect:   op.DatabaseDialect,
		cmd:       op.Cmd,
		DB:        op.Database,
		Cache:     op.Cache,
		container: op.Container,
		Logger:    op.Logger,
		Events:    op.Events,
		storage:   op.Storage,
	}
}

// Args returns a detached copy of this invocation's command arguments.
func (app *App) Args() []string { return slices.Clone(app.args) }
