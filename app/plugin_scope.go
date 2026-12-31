package app

import (
	"context"

	"github.com/go-co-op/gocron/v2"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/google/uuid"
)

// forPlugin builds a plugin scope with shared services, plugin logging fields,
// and dispatch and scheduling operations restricted to the plugin's namespace.
func (app *App) forPlugin(p plugin.Plugin) *plugin.App {
	namespace := p.Name()
	return plugin.NewAppForPlugin(
		&plugin.Options{
			Plugin:          p,
			Instrumentation: app.instrumentation,
			Events:          app.eventClient(namespace),
			Database:        app.database,
			DatabaseDialect: app.Dialect(),
			Cache:           app.cache,
			Logger:          app.logger.With("plugin", namespace),
			Container:       app.services,
			Sessions:        app.sessions,
			Translator:      app.Translator(),
			Storage:         app.storage,
			ValidateDispatch: func(name string, requirements job.DispatchRequirements) error {
				return app.validateDispatch(namespace, name, requirements)
			},
			DispatchTx: func(ctx context.Context, tx database.DBTX, name string, data []byte, config job.DispatchConfig) (string, error) {
				return app.dispatchTx(ctx, tx, namespace, name, data, config)
			},
			Dispatch: func(ctx context.Context, name string, payload []byte, config job.DispatchConfig) error {
				return app.dispatch(ctx, namespace, name, payload, config)
			},
			Schedule: func(crontab string, task func(context.Context) error, config scheduler.JobConfig) error {
				return app.schedule(crontab, namespace, task, config)
			},
			ScheduledJobs:      func() []gocron.Job { return app.scheduledJobs(namespace) },
			RemoveScheduledJob: func(id uuid.UUID) error { return app.removeScheduledJob(namespace, id) },
			ScheduleDispatch: func(crontab, name string, payload []byte, config job.DispatchConfig, schedule scheduler.JobConfig) error {
				return app.scheduleDispatch(crontab, namespace, name, payload, config, schedule)
			},
		},
	)
}
