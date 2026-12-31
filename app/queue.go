package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
	"github.com/go-hypercube/go-hypercube/job"
	payloadcrypto "github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/namespaced"
	"github.com/go-hypercube/go-hypercube/observe"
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
	j, _, ok := app.lookupJobPolicy(namespace, name)
	return j, ok
}

// jobRegistration retains registration-time identity and policy.
type jobRegistration struct {
	// job supplies live handler behavior.
	job job.Job
	// index locates the public registration list entry.
	index int
	// required snapshots the optional policy.
	required bool
}

// lookupJobPolicy reads the job and policy in one locked snapshot.
func (app *App) lookupJobPolicy(namespace, name string) (job.Job, bool, bool) {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	if r, ok := app.jobRegistrations[[2]string{namespace, name}]; ok {
		return r.job, r.required || app.payloadProtector.RequireAll(), true
	}
	return nil, false, false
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
	if len(jobs) > 0 && reflectutil.IsNil(app.queue) {
		return fmt.Errorf("register jobs in namespace %q: %w", namespace, queue.ErrQueueRequired)
	}
	// Validate the full batch before replacing or adding any registrations.
	registrations := make([]jobRegistration, len(jobs))
	names := make([]string, len(jobs))
	for i, j := range jobs {
		if reflectutil.IsNil(j) {
			return fmt.Errorf("register job in namespace %q: %w", namespace, job.ErrNilJob)
		}
		names[i] = j.Name()
		if names[i] == "" {
			return fmt.Errorf("register job in namespace %q: %w", namespace, job.ErrEmptyName)
		}
		required := job.PayloadEncryptionRequiredFor(j)
		if (required || app.payloadProtector.RequireAll()) && !app.payloadProtector.Enabled() {
			return payloadcrypto.ErrUnavailable
		}
		registrations[i] = jobRegistration{job: j, required: required}
	}
	if app.jobRegistrations == nil {
		app.jobRegistrations = make(map[[2]string]jobRegistration)
	}
	for n, j := range jobs {
		key := [2]string{namespace, names[n]}
		entry := registrations[n]
		registered := job.NewNamespaced(namespace, j)
		if previous, ok := app.jobRegistrations[key]; ok {
			entry.index = previous.index
			app.jobs[entry.index] = registered
		} else {
			entry.index = len(app.jobs)
			app.jobs = append(app.jobs, registered)
		}
		app.jobRegistrations[key] = entry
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
	action := observation.BeginInstrumented(ctx, app.eventClient(namespace), app.instrumentation, observe.Operation{Component: "job", Name: jobName, Kind: observe.KindProducer, Namespace: namespace}, "dispatch", func(op event.Operation) any {
		return job.DispatchEvent{Operation: op, Namespace: namespace, JobName: jobName, QueueName: queueName, MessageID: messageID}
	})
	ctx = action.Context(ctx)
	sensitive := false
	submitted := false
	defer func() {
		if value := recover(); value != nil {
			if !sensitive {
				action.Finish(ctx, fmt.Errorf("operation panicked: %v", value))
				panic(value)
			}
			classification := job.ErrDispatchUnavailable
			if submitted {
				classification = job.ErrDispatchUncertain
			}
			err = protectedDiagnostic("protected_job_dispatch_panic", errors.Join(classification, &JobPanicError{Value: value}))
		}
		if sensitive && err != nil {
			err = protectedDiagnostic("protected_job_dispatch_failure", err)
		}
		action.End(ctx, &err)
	}()
	if err := app.executionError(); err != nil {
		return errors.Join(job.ErrDispatchUnavailable, err)
	}
	if reflectutil.IsNil(app.queue) {
		return errors.Join(job.ErrDispatchUnavailable, queue.ErrQueueRequired)
	}
	msg, prepareErr := app.prepareDispatch(ctx, namespace, jobName, payload, config, messageID, &sensitive)
	if prepareErr != nil {
		return prepareErr
	}
	sensitive = msg.PayloadEncoding == queue.PayloadEncodingEncrypted
	queueName = msg.QueueName
	action.Queue(queueName)
	submitted = true
	if err := app.queue.Push(ctx, msg); err != nil {
		return fmt.Errorf("dispatch job %q in namespace %q: %w", jobName, namespace, errors.Join(job.ErrDispatchUncertain, err))
	}
	return nil
}

// ValidateDispatch validates a framework job without rendering, sealing, or queue I/O.
func (app *App) ValidateDispatch(name string, requirements job.DispatchRequirements) error {
	return app.validateDispatch(hostAppNamespace, name, requirements)
}

// validateDispatch checks scoped policy and lifecycle without invoking collaborators.
func (app *App) validateDispatch(namespace, name string, requirements job.DispatchRequirements) error {
	if err := app.executionError(); err != nil {
		return errors.Join(job.ErrDispatchUnavailable, err)
	}
	if reflectutil.IsNil(app.queue) {
		return errors.Join(job.ErrDispatchUnavailable, queue.ErrQueueRequired)
	}
	j, required, ok := app.lookupJobPolicy(namespace, name)
	if !ok {
		return job.ErrDispatchUnavailable
	}
	if requirements.PayloadEncryption && !required {
		return errors.Join(job.ErrDispatchUnavailable, payloadcrypto.ErrEncryptionRequired)
	}
	if required && !app.payloadProtector.Enabled() {
		return errors.Join(job.ErrDispatchUnavailable, payloadcrypto.ErrUnavailable)
	}
	if job.VisibilityTimeoutFor(j) < 0 {
		return errors.Join(job.ErrDispatchUnavailable, queue.ErrInvalidArgument)
	}
	return nil
}

// prepareDispatch snapshots registration, routing and encryption before persistence.
func (app *App) prepareDispatch(ctx context.Context, namespace, jobName string, payload []byte, config job.DispatchConfig, messageID string, sensitive *bool) (*queue.Message, error) {
	j, required, ok := app.lookupJobPolicy(namespace, jobName)
	if sensitive != nil {
		*sensitive = required
	}
	if !ok {
		return nil, fmt.Errorf("job %q not found in namespace %q: %w", jobName, namespace, job.ErrDispatchUnavailable)
	}

	if err := ctx.Err(); err != nil {
		return nil, errors.Join(job.ErrDispatchUnavailable, err)
	}

	visibilityTimeout := config.VisibilityTimeout
	if visibilityTimeout == 0 {
		visibilityTimeout = job.VisibilityTimeoutFor(j)
	}
	if visibilityTimeout == 0 {
		visibilityTimeout = DefaultVisibilityTimeout
	}

	if visibilityTimeout < 0 || config.Delay < 0 {
		return nil, errors.Join(job.ErrDispatchUnavailable, queue.ErrInvalidArgument)
	}
	queueName := job.QueueNameFor(j)
	msg := &queue.Message{
		ID:                messageID,
		QueueName:         queueName,
		Namespace:         namespace,
		JobName:           jobName,
		Delay:             config.Delay,
		Payload:           payload,
		VisibilityTimeout: visibilityTimeout,
	}
	if required {
		protected, err := app.payloadProtector.Seal(ctx, payloadMetadata(msg), payload)
		if err != nil {
			return nil, errors.Join(job.ErrDispatchUnavailable, err)
		}
		msg.Payload = protected
		msg.PayloadEncoding = queue.PayloadEncodingEncrypted
	}
	msg.Extra = injectJobContext(ctx, app.instrumentation, msg.Extra)

	return msg, nil
}
