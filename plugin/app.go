package plugin

import (
	"context"
	"database/sql"
	"log/slog"

	"github.com/go-co-op/gocron/v2"
	"github.com/google/uuid"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/go-hypercube/go-hypercube/internal/container"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/observe"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/go-hypercube/go-hypercube/session"
	"github.com/go-hypercube/go-hypercube/storage"
)

// App supplies shared dependencies and operations scoped to a plugin's namespace.
type App struct {
	// dispatchTx records intent within the caller-owned transaction.
	dispatchTx func(context.Context, database.DBTX, string, []byte, job.DispatchConfig) (string, error)
	// instrumentation is the optional caller-owned production observer.
	instrumentation observe.Instrumentation
	plugin          Plugin

	// DB is the caller-owned shared SQL connection; it may be nil in SQL-free scopes.
	DB *sql.DB
	// Dialect is empty when the shared SQL connection is absent.
	Dialect database.Dialect
	// Cache is optional and caller-owned; nil stays nil in execution scopes.
	Cache cache.Cache

	Logger *slog.Logger

	// Events shares the application bus under this execution scope's namespace.
	Events *event.Client

	// sessions is the host application's shared session provider.
	sessions *session.Provider
	// translator is the host application's shared immutable message translator.
	translator *i18n.Translator
	// storage is the host application's shared disk manager.
	storage *storage.Manager

	container *container.ServiceContainer
	// validateDispatch checks scoped enqueue readiness without I/O.
	validateDispatch   func(string, job.DispatchRequirements) error
	dispatch           func(context.Context, string, []byte, job.DispatchConfig) error
	schedule           func(string, func(context.Context) error, scheduler.JobConfig) error
	scheduleDispatch   func(string, string, []byte, job.DispatchConfig, scheduler.JobConfig) error
	scheduledJobs      func() []gocron.Job
	removeScheduledJob func(uuid.UUID) error
}

// Options supplies the host application's dependencies and scoped plugin operations.
type Options struct {
	// DispatchTx records a job in the current namespace and supplied transaction.
	DispatchTx func(context.Context, database.DBTX, string, []byte, job.DispatchConfig) (string, error)
	// Instrumentation supplies optional caller-owned production instrumentation.
	Instrumentation observe.Instrumentation
	// Sessions supplies the host provider, which may be nil; no replacement is created.
	Sessions *session.Provider
	// Translator supplies the host application's message translator.
	Translator *i18n.Translator
	// Storage supplies the host application's disk manager; drivers remain caller-owned.
	Storage *storage.Manager
	// Events is the application-owned notification client.
	Events *event.Client
	// DatabaseDialect is empty when Database is nil.
	DatabaseDialect database.Dialect
	Plugin          Plugin
	// Database is the optional, caller-owned shared SQL connection.
	Database *sql.DB
	// Cache is optional and caller-owned; nil stays nil in execution scopes.
	Cache     cache.Cache
	Logger    *slog.Logger
	Container *container.ServiceContainer
	// ValidateDispatch checks scoped enqueue readiness without I/O.
	ValidateDispatch func(string, job.DispatchRequirements) error
	// Dispatch enqueues a job in this plugin's namespace. Supplied by the framework.
	Dispatch func(context.Context, string, []byte, job.DispatchConfig) error
	// Schedule schedules a callback for direct execution. Supplied by the framework.
	Schedule func(string, func(context.Context) error, scheduler.JobConfig) error
	// ScheduleDispatch schedules enqueueing a job in this plugin's namespace.
	ScheduleDispatch func(string, string, []byte, job.DispatchConfig, scheduler.JobConfig) error
	// ScheduledJobs lists only this plugin's schedules. Supplied by the framework.
	ScheduledJobs func() []gocron.Job
	// RemoveScheduledJob removes only this plugin's schedules.
	RemoveScheduledJob func(uuid.UUID) error
}

// NewAppForPlugin copies supplied dependencies and operations without creating defaults.
func NewAppForPlugin(op *Options) *App {
	return &App{
		dispatchTx:         op.DispatchTx,
		Dialect:            op.DatabaseDialect,
		instrumentation:    op.Instrumentation,
		plugin:             op.Plugin,
		DB:                 op.Database,
		Cache:              op.Cache,
		container:          op.Container,
		Logger:             op.Logger,
		Events:             op.Events,
		sessions:           op.Sessions,
		translator:         op.Translator,
		storage:            op.Storage,
		dispatch:           op.Dispatch,
		validateDispatch:   op.ValidateDispatch,
		schedule:           op.Schedule,
		scheduleDispatch:   op.ScheduleDispatch,
		scheduledJobs:      op.ScheduledJobs,
		removeScheduledJob: op.RemoveScheduledJob,
	}
}

// Sessions returns the host application's provider, which may be nil; scopes create no replacement.
func (app *App) Sessions() *session.Provider { return app.sessions }

// Translator returns the host application's shared immutable message translator.
func (app *App) Translator() *i18n.Translator { return app.translator }

// Instrumentation returns the optional caller-owned production observer.
func (app *App) Instrumentation() observe.Instrumentation { return app.instrumentation }
