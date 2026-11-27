package app

import (
	"context"

	"github.com/go-co-op/gocron/v2"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/google/uuid"
)

// forJob builds a job scope with shared services, delivery logging fields, and
// dispatch and scheduling operations restricted to the message's namespace.
func (app *App) forJob(j job.Job, msg *queue.Message, extendVisibility func(context.Context) error) *job.App {
	return job.NewAppForJob(&job.Options{
		Job:              j,
		Database:         app.database,
		DatabaseDialect:  app.Dialect(),
		Cache:            app.cache,
		Logger:           app.logger.With("namespace", msg.Namespace, "job_name", msg.JobName, "msg_id", msg.ID, "queue_name", msg.QueueName, "attempt", msg.Attempt),
		Container:        app.services,
		ExtendVisibility: extendVisibility,
		Dispatch: func(ctx context.Context, name string, payload []byte, config job.DispatchConfig) error {
			return app.dispatch(ctx, msg.Namespace, name, payload, config)
		},
		Schedule: func(crontab string, task func(context.Context) error, config scheduler.JobConfig) error {
			return app.schedule(crontab, msg.Namespace, task, config)
		},
		ScheduleDispatch: func(crontab, name string, payload []byte, config job.DispatchConfig, schedule scheduler.JobConfig) error {
			return app.scheduleDispatch(crontab, msg.Namespace, name, payload, config, schedule)
		},
		ScheduledJobs:      func() []gocron.Job { return app.scheduledJobs(msg.Namespace) },
		RemoveScheduledJob: func(id uuid.UUID) error { return app.removeScheduledJob(msg.Namespace, id) },
	})
}
