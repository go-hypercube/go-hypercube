package app

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/health"
	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/go-hypercube/go-hypercube/internal/container"
	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/go-hypercube/go-hypercube/namespaced"
	"github.com/go-hypercube/go-hypercube/observe"
	"github.com/go-hypercube/go-hypercube/outbox"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/go-hypercube/go-hypercube/seeder"
	"github.com/go-hypercube/go-hypercube/session"
	"github.com/go-hypercube/go-hypercube/storage"
)

// App coordinates the framework lifecycle and shares dependencies with execution scopes.
type App struct {
	// instrumentation is the optional caller-owned production observer.
	instrumentation observe.Instrumentation
	// health runs immutable selected dependency checks.
	health *health.Runner
	// draining permanently closes the readiness gate under stateMu.
	draining bool

	database *sql.DB
	dialect  database.Dialect
	cache    cache.Cache

	// sessions supplies the shared session provider selected during construction.
	sessions *session.Provider
	// translator supplies the shared immutable application message catalogs.
	translator atomic.Pointer[i18n.Translator]
	// storage supplies the shared disk registrations; its drivers remain caller-owned.
	storage *storage.Manager

	// plugins starts in registration order. initPlugins topologically sorts it by
	// Dependencies(), placing each dependency before the plugins that require it
	// (e.g. catalog before checkout when checkout depends on catalog).
	plugins []plugin.Plugin

	migrations namespaced.NamespacedSlice[*migration.Migration]
	seeders    namespaced.NamespacedSlice[seeder.Seeder]
	cmds       namespaced.NamespacedSlice[cmd.Command]
	jobs       namespaced.NamespacedSlice[job.Job]
	// jobRegistrations snapshots identity and encryption policy under stateMu.
	jobRegistrations map[[2]string]jobRegistration
	// payloadProtector is immutable shared payload protection.
	payloadProtector *payload.Protector

	// outbox records optional transactional delivery intent.
	outbox    *outbox.Store
	queue     queue.Queue
	scheduler *scheduler.Scheduler

	// services stores shared instances bound and resolved by type and optional name.
	services *container.ServiceContainer

	logger *slog.Logger

	// events owns all event listener workers and their shutdown.
	events *event.Bus

	// stateMu protects lifecycle state and component registrations; callbacks run unlocked.
	stateMu sync.Mutex
	// phase tracks setup, boot, and shutdown progress and controls which operations are allowed.
	phase lifecyclePhase
	// phaseDone is closed when the active lifecycle operation finishes, waking waiting callers.
	phaseDone chan struct{}
	// started records plugins before Register is called, including one whose registration fails.
	// Shutdown hooks run in reverse order to release dependents before their dependencies.
	started []plugin.Plugin
	// startupErr retains a terminal setup or boot failure, including any cleanup errors.
	startupErr error
	// shutdownErr retains the cleanup result so repeated Shutdown calls return the same error.
	shutdownErr error
}

// New validates dependencies and constructs an application with shared service defaults.
func New(op *Options) (*App, error) {
	if op == nil {
		return nil, errors.New("app options are required")
	}
	if err := op.validate(); err != nil {
		return nil, err
	}
	runner, err := health.New(op.Health)
	if err != nil {
		return nil, err
	}
	protector := op.JobPayloadEncryption
	if protector == nil {
		var err error
		protector, err = payload.New(payload.Options{})
		if err != nil {
			return nil, err
		}
	}
	translator := op.Translator
	if translator == nil {
		var err error
		translator, err = i18n.Default()
		if err != nil {
			return nil, err
		}
	}
	sessions := op.Sessions
	if sessions == nil && op.Cache != nil {
		var err error
		sessions, err = session.New(session.Options{Store: session.CacheStore{Cache: op.Cache}})
		if err != nil {
			return nil, err
		}
	}
	if sessions != nil {
		if err := sessions.Validate(); err != nil {
			return nil, fmt.Errorf("application sessions: %w", err)
		}
	}
	eventOptions := op.EventOptions
	eventOptions.Logger = op.Logger
	events, err := event.New(eventOptions)
	if err != nil {
		return nil, err
	}
	files := op.Storage
	if files == nil {
		files = &storage.Manager{}
	}
	application := &App{
		health:           runner,
		instrumentation:  op.Instrumentation,
		events:           events,
		payloadProtector: protector,
		database:         op.Database,
		dialect:          op.DatabaseDialect,
		cache:            op.Cache,
		logger:           op.Logger,
		queue:            op.Queue,
		outbox:           op.Outbox,
		services:         container.NewServiceContainer(),
		scheduler:        op.Scheduler,
		sessions:         sessions,
		storage:          files,
	}
	application.translator.Store(translator)
	return application, nil
}

// DB returns the caller-owned shared SQL connection, or nil for SQL-free apps.
func (app *App) DB() *sql.DB { return app.database }

// Cache returns the caller-owned cache backend, or nil when omitted.
func (app *App) Cache() cache.Cache { return app.cache }

// Logger returns the application logger.
func (app *App) Logger() *slog.Logger { return app.logger }

// Dialect returns the shared SQL dialect, or the empty value when SQL is absent.
func (app *App) Dialect() database.Dialect { return app.dialect }

// Sessions returns the selected session provider, or nil without cache or an override.
func (app *App) Sessions() *session.Provider { return app.sessions }

// Translator returns the shared, immutable application message translator.
func (app *App) Translator() *i18n.Translator { return app.translator.Load() }

// Options supplies application dependencies and optional shared service overrides.
type Options struct {
	// Outbox optionally enables encrypted transactional job dispatch.
	Outbox *outbox.Store
	// Instrumentation supplies optional caller-owned production instrumentation.
	Instrumentation observe.Instrumentation
	// Health selects explicit readiness checks; zero enables lifecycle-only health.
	Health health.Options
	// JobPayloadEncryption supplies payload protection; nil disables encryption.
	JobPayloadEncryption *payload.Protector
	// Storage optionally supplies immutable typed disk registrations. The caller
	// owns each driver; nil selects an empty manager without a default disk.
	Storage *storage.Manager
	// EventOptions configures listener defaults; Logger is supplied by the app.
	EventOptions event.Options
	// Translator optionally overrides built-in catalogs and the default locale.
	Translator *i18n.Translator
	// Sessions optionally selects shared session storage and token behavior.
	Sessions *session.Provider
	// Scheduler is optional. Its owner controls Start and Shutdown.
	Scheduler *scheduler.Scheduler
	// Queue is optional and caller-owned; jobs and workers require it.
	Queue queue.Queue
	// Database is optional and caller-owned; omit DatabaseDialect when nil.
	Database *sql.DB
	// DatabaseDialect must match Database; leave empty when Database is nil.
	DatabaseDialect database.Dialect
	// Cache is optional and caller-owned; nil stays nil in execution scopes.
	Cache  cache.Cache
	Logger *slog.Logger
}

// validate checks that all required dependencies are supplied and the database
// dialect is supported.
func (o Options) validate() error {
	if o.Outbox != nil && (!o.Outbox.Matches(o.Database, o.DatabaseDialect) || reflectutil.IsNil(o.Queue)) {
		return outbox.ErrInvalidOptions
	}
	if o.Queue != nil && reflectutil.IsNil(o.Queue) {
		return queue.ErrQueueRequired
	}
	if o.Cache != nil && reflectutil.IsNil(o.Cache) {
		return cache.ErrCacheRequired
	}
	if o.Logger == nil {
		return errors.New("logger is required")
	}
	if o.Database == nil {
		if o.DatabaseDialect != "" {
			return fmt.Errorf("database dialect %q configured without a connection: %w", o.DatabaseDialect, database.ErrDatabaseRequired)
		}
		return nil
	}
	return o.DatabaseDialect.Validate()
}

// Instrumentation returns the optional caller-owned production observer.
func (app *App) Instrumentation() observe.Instrumentation { return app.instrumentation }
