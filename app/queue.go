package app

import (
	"context"
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/namespaced"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/google/uuid"
)

// DefaultVisibilityTimeout is stamped on dispatches without an explicit or
// per-job lease. Its two-minute lease exceeds WorkerOptions' default budgets:
// JobTimeout (one minute for the handler) and SettlementTimeout (five seconds
// for Ack, Retry, or DeadLetter), set by WorkerOptions.applyDefaults.
const DefaultVisibilityTimeout = 2 * time.Minute

// Jobs returns all jobs registered with the app across every namespace.
func (app *App) Jobs() namespaced.NamespacedSlice[job.Job] {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	return snapshotEntries(app.jobs)
}

// lookupJob reads registrations under their lock; callers execute the job unlocked.
func (app *App) lookupJob(namespace, name string) (job.Job, bool) {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	return app.jobs.Get(namespace, name)
}

// RegisterJob registers jobs under the framework's own reserved namespace, as
// opposed to a plugin's namespace.
func (app *App) RegisterJob(jobs ...job.Job) error {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	if err := app.registrationErrorLocked(); err != nil {
		return err
	}
	return app.registerJobForNamespace(hostAppNamespace, jobs...)
}

// registerJobForNamespace wraps each job in a job.Namespaced under namespace
// and adds it to app.jobs. A job is live behavior, so re-registering the same
// (namespace, name) replaces the existing entry in place.
func (app *App) registerJobForNamespace(namespace string, jobs ...job.Job) error {
	// Validate the full batch before replacing or adding any registrations.
	for _, j := range jobs {
		if reflectutil.IsNil(j) {
			return fmt.Errorf("register job in namespace %q: %w", namespace, job.ErrNilJob)
		}
		if j.Name() == "" {
			return fmt.Errorf("register job in namespace %q: %w", namespace, job.ErrEmptyName)
		}
	}
	for _, j := range jobs {
		namespaced := job.NewNamespaced(namespace, j)

		replaced := false
		for i, existing := range app.jobs {
			if existing.Namespace == namespace && existing.Item.Name() == j.Name() {
				app.jobs[i] = namespaced
				replaced = true
				break
			}
		}
		if !replaced {
			app.jobs = append(app.jobs, namespaced)
		}
	}
	return nil
}

// Dispatch enqueues jobName for processing in the framework namespace.
func (app *App) Dispatch(ctx context.Context, jobName string, payload []byte, config job.DispatchConfig) error {
	return app.dispatch(ctx, hostAppNamespace, jobName, payload, config)
}

// dispatch enqueues a registered job in namespace, resolving its visibility
// timeout from the dispatch configuration, job policy, or framework default.
func (app *App) dispatch(ctx context.Context, namespace, jobName string, payload []byte, config job.DispatchConfig) (err error) {
	messageID := uuid.NewString()
	queueName := ""
	action := observation.Begin(ctx, app.eventClient(namespace), "dispatch", func(op event.Operation) any {
		return job.DispatchEvent{Operation: op, Namespace: namespace, JobName: jobName, QueueName: queueName, MessageID: messageID}
	})
	defer action.End(ctx, &err)
	if err := app.executionError(); err != nil {
		return err
	}
	j, ok := app.lookupJob(namespace, jobName)
	if !ok {
		return fmt.Errorf("job %q not found in namespace %q", jobName, namespace)
	}

	visibilityTimeout := config.VisibilityTimeout
	if visibilityTimeout == 0 {
		visibilityTimeout = job.VisibilityTimeoutFor(j)
	}
	if visibilityTimeout == 0 {
		visibilityTimeout = DefaultVisibilityTimeout
	}

	if visibilityTimeout < 0 || config.Delay < 0 {
		return fmt.Errorf("dispatch job %q: %w", jobName, queue.ErrInvalidArgument)
	}
	queueName = job.QueueNameFor(j)
	msg := &queue.Message{
		ID:                messageID,
		QueueName:         queueName,
		Namespace:         namespace,
		JobName:           jobName,
		Delay:             config.Delay,
		Payload:           payload,
		VisibilityTimeout: visibilityTimeout,
	}
	if err := app.queue.Push(ctx, msg); err != nil {
		return fmt.Errorf("dispatch job %q in namespace %q: %w", jobName, namespace, err)
	}
	return nil
}
