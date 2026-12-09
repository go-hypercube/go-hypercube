package cmd

import (
	"database/sql"
	"log/slog"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/container"
)

type App struct {
	cmd Command

	DB      *sql.DB
	Dialect database.Dialect
	Cache   cache.Cache

	Logger *slog.Logger

	// Events shares the application bus under this execution scope's namespace.
	Events *event.Client

	container *container.ServiceContainer
}

type Options struct {
	// Events is the application-owned notification client.
	Events          *event.Client
	DatabaseDialect database.Dialect
	Cmd             Command
	Database        *sql.DB
	Cache           cache.Cache
	Logger          *slog.Logger
	Container       *container.ServiceContainer
}

func NewAppForCmd(op *Options) *App {
	return &App{
		Dialect:   op.DatabaseDialect,
		cmd:       op.Cmd,
		DB:        op.Database,
		Cache:     op.Cache,
		container: op.Container,
		Logger:    op.Logger,
		Events:    op.Events,
	}
}
