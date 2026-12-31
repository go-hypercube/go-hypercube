package job

import (
	"context"
	"database/sql"
	"log/slog"

	"github.com/go-co-op/gocron/v2"
	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/container"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/go-hypercube/go-hypercube/storage"
	"github.com/google/uuid"
)

// App supplies shared dependencies and operations scoped to an executing job.
type App struct {
	// dispatchTx records intent within the caller-owned transaction.
	dispatchTx func(context.Context, database.DBTX, string, []byte, DispatchConfig) (string, error)
	job        Job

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

	container          *container.ServiceContainer
	dispatch           func(context.Context, string, []byte, DispatchConfig) error
	extendVisibility   func(context.Context) error
	schedule           func(string, func(context.Context) error, scheduler.JobConfig) error
	scheduleDispatch   func(string, string, []byte, DispatchConfig, scheduler.JobConfig) error
	scheduledJobs      func() []gocron.Job
	removeScheduledJob func(uuid.UUID) error
}

// Options supplies the host application's dependencies and scoped job operations.
type Options struct {
	// DispatchTx records a job in the current namespace and supplied transaction.
	DispatchTx func(context.Context, database.DBTX, string, []byte, DispatchConfig) (string, error)
	// Storage supplies the host application's disk manager; drivers remain caller-owned.
	Storage *storage.Manager
	// Events is the application-owned notification client.
	Events *event.Client
	// DatabaseDialect is empty when Database is nil.
	DatabaseDialect database.Dialect
	Job             Job
	// Database is the optional, caller-owned shared SQL connection.
	Database *sql.DB
	// Cache is optional and caller-owned; nil stays nil in execution scopes.
	Cache     cache.Cache
	Logger    *slog.Logger
	Container *container.ServiceContainer
	// Dispatch enqueues a job in the running job's namespace. Supplied by the framework.
	Dispatch func(context.Context, string, []byte, DispatchConfig) error
	// ExtendVisibility renews the running delivery. Supplied by the framework.
	ExtendVisibility func(context.Context) error
	// Schedule schedules a callback in the running job's namespace. Supplied by the framework.
	Schedule func(string, func(context.Context) error, scheduler.JobConfig) error
	// ScheduleDispatch schedules enqueueing in the running job's namespace.
	ScheduleDispatch func(string, string, []byte, DispatchConfig, scheduler.JobConfig) error
	// ScheduledJobs lists schedules in the running job's namespace.
	ScheduledJobs func() []gocron.Job
	// RemoveScheduledJob removes only schedules in the running job's namespace.
	RemoveScheduledJob func(uuid.UUID) error
}

// NewAppForJob copies supplied dependencies and operations without creating defaults.
func NewAppForJob(op *Options) *App {
	return &App{
		dispatchTx:         op.DispatchTx,
		Dialect:            op.DatabaseDialect,
		job:                op.Job,
		DB:                 op.Database,
		Cache:              op.Cache,
		container:          op.Container,
		Logger:             op.Logger,
		Events:             op.Events,
		storage:            op.Storage,
		dispatch:           op.Dispatch,
		extendVisibility:   op.ExtendVisibility,
		schedule:           op.Schedule,
		scheduleDispatch:   op.ScheduleDispatch,
		scheduledJobs:      op.ScheduledJobs,
		removeScheduledJob: op.RemoveScheduledJob,
	}
}
