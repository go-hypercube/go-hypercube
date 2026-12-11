package seeder

import (
	"database/sql"
	"log/slog"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/container"
	"github.com/go-hypercube/go-hypercube/storage"
)

// App supplies shared dependencies for an executing seeder.
type App struct {
	seeder Seeder

	DB      *sql.DB
	Dialect database.Dialect
	Cache   cache.Cache

	Logger *slog.Logger

	// Events shares the application bus under this execution scope's namespace.
	Events *event.Client

	// storage is the host application's shared disk manager.
	storage *storage.Manager

	container *container.ServiceContainer
}

// Options supplies the host application's dependencies for a seeder scope.
type Options struct {
	// Storage supplies the host application's disk manager; drivers remain caller-owned.
	Storage *storage.Manager
	// Events is the application-owned notification client.
	Events          *event.Client
	DatabaseDialect database.Dialect
	Seeder          Seeder
	Database        *sql.DB
	Cache           cache.Cache
	Logger          *slog.Logger
	Container       *container.ServiceContainer
}

// NewAppForSeeder copies supplied dependencies without creating defaults.
func NewAppForSeeder(op *Options) *App {
	return &App{
		Dialect:   op.DatabaseDialect,
		seeder:    op.Seeder,
		DB:        op.Database,
		Cache:     op.Cache,
		container: op.Container,
		Logger:    op.Logger,
		Events:    op.Events,
		storage:   op.Storage,
	}
}
