package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-co-op/gocron/v2"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/observe"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/google/uuid"
)

// ErrSchedulerUnavailable indicates that Options.Scheduler was not supplied.
var ErrSchedulerUnavailable = errors.New("scheduler is unavailable: supply Options.Scheduler")

// Schedule schedules direct callback execution. The host starts the supplied
// scheduler after Boot succeeds and shuts it down during teardown.
// The configuration sets its ID, name, tags, and execution options.
// The app supplies the host namespace.
func (app *App) Schedule(crontab string, task func(context.Context) error, config scheduler.JobConfig) error {
	return app.schedule(crontab, hostAppNamespace, task, config)
}

// schedule adds a callback schedule under namespace, overriding config.Namespace.
// It rejects execution after failure or shutdown and requires a scheduler.
func (app *App) schedule(crontab, namespace string, task func(context.Context) error, config scheduler.JobConfig) error {
	if err := app.executionError(); err != nil {
		return err
	}
	if app.scheduler == nil {
		return ErrSchedulerUnavailable
	}
	if task == nil {
		return scheduler.ErrNilTask
	}
	config.Namespace = namespace
	if config.ID == uuid.Nil {
		config.ID = uuid.New()
	}
	id, name := config.ID, config.Name
	observed := func(ctx context.Context) (err error) {
		action := observation.BeginInstrumented(ctx, app.eventClient(namespace), app.instrumentation, observe.Operation{Component: "schedule", Name: name, Kind: observe.KindInternal, Namespace: namespace}, "run", func(op event.Operation) any {
			return scheduler.Event{Operation: op, Namespace: namespace, Name: name, ScheduleID: id}
		})
		ctx = action.Context(ctx)
		defer action.End(ctx, &err)
		return task(ctx)
	}
	_, err := app.scheduler.Schedule(crontab, observed, config)
	return err
}

// ScheduleDispatch schedules recurring enqueueing in the framework namespace.
// Queue workers execute the job, including retries and dead-letter handling.
func (app *App) ScheduleDispatch(crontab, jobName string, payload []byte, config job.DispatchConfig, schedule scheduler.JobConfig) error {
	return app.scheduleDispatch(crontab, hostAppNamespace, jobName, payload, config, schedule)
}

// scheduleDispatch adds a recurring dispatch of jobName in namespace and wraps
// scheduling errors with the job and namespace.
func (app *App) scheduleDispatch(crontab, namespace, jobName string, payload []byte, config job.DispatchConfig, schedule scheduler.JobConfig) error {
	if err := app.executionError(); err != nil {
		return err
	}
	if app.scheduler == nil {
		return ErrSchedulerUnavailable
	}
	if app.queue == nil {
		return fmt.Errorf("schedule job %q in namespace %q: %w", jobName, namespace, errors.Join(job.ErrDispatchUnavailable, queue.ErrQueueRequired))
	}
	err := app.schedule(crontab, namespace, func(ctx context.Context) error {
		return app.dispatch(ctx, namespace, jobName, payload, config)
	}, schedule)
	if err != nil {
		return fmt.Errorf("schedule job %q in namespace %q: %w", jobName, namespace, err)
	}
	return nil
}

// ScheduledJobs lists all cron schedules, including those owned by plugins.
// Job handles expose ID, Name, Tags, Schedule, NextRun, and RunNow.
func (app *App) ScheduledJobs() []gocron.Job {
	if app.scheduler == nil {
		return nil
	}
	return app.scheduler.Jobs()
}

// scheduledJobs lists schedules owned by namespace, or returns nil when no
// scheduler is configured.
func (app *App) scheduledJobs(namespace string) []gocron.Job {
	if app.scheduler == nil {
		return nil
	}
	return app.scheduler.JobsInNamespace(namespace)
}

// RemoveScheduledJob removes a cron by ID and cancels its running task context.
func (app *App) RemoveScheduledJob(id uuid.UUID) error {
	if app.scheduler == nil {
		return ErrSchedulerUnavailable
	}
	return app.scheduler.RemoveJob(id)
}

// removeScheduledJob removes the schedule identified by id only within namespace.
// It returns ErrSchedulerUnavailable when no scheduler is configured.
func (app *App) removeScheduledJob(namespace string, id uuid.UUID) error {
	if app.scheduler == nil {
		return ErrSchedulerUnavailable
	}
	return app.scheduler.RemoveJobInNamespace(namespace, id)
}
