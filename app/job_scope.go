package app

import (
	"context"

	"github.com/go-co-op/gocron/v2"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/google/uuid"
)

// forJob builds a job scope with shared services, delivery logging fields, and
// dispatch and scheduling operations restricted to the message's namespace.
func (app *App) forJob(j job.Job, msg *queue.Message, extendVisibility func(context.Context) error) *job.App {
	// The scope may outlive this delivery, which belongs to the driver after settlement.
	namespace := msg.Namespace
	return job.NewAppForJob(&job.Options{
		Job:              j,
		Events:           app.eventClient(namespace),
		Database:         app.database,
		DatabaseDialect:  app.Dialect(),
		Cache:            app.cache,
		Logger:           app.logger.With("namespace", msg.Namespace, "job_name", msg.JobName, "msg_id", msg.ID, "queue_name", msg.QueueName, "attempt", msg.Attempt),
		Container:        app.services,
		Storage:          app.storage,
		ExtendVisibility: extendVisibility,
		DispatchTx: func(ctx context.Context, tx database.DBTX, name string, data []byte, config job.DispatchConfig) (string, error) {
			return app.dispatchTx(ctx, tx, namespace, name, data, config)
		},
		Dispatch: func(ctx context.Context, name string, payload []byte, config job.DispatchConfig) error {
			return app.dispatch(ctx, namespace, name, payload, config)
		},
		Schedule: func(crontab string, task func(context.Context) error, config scheduler.JobConfig) error {
			return app.schedule(crontab, namespace, task, config)
		},
		ScheduleDispatch: func(crontab, name string, payload []byte, config job.DispatchConfig, schedule scheduler.JobConfig) error {
			return app.scheduleDispatch(crontab, namespace, name, payload, config, schedule)
		},
		ScheduledJobs:      func() []gocron.Job { return app.scheduledJobs(namespace) },
		RemoveScheduledJob: func(id uuid.UUID) error { return app.removeScheduledJob(namespace, id) },
	})
}
