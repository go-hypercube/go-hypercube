package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-co-op/gocron/v2"
	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/go-hypercube/go-hypercube/scheduler"
	memoryqueue "github.com/go-hypercube/hypercube-queue-memory"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type scheduledDelivery struct {
	ctx context.Context
	msg *queue.Message
}

type scheduledQueue struct {
	queue.Queue
	deliveries chan scheduledDelivery
	block      bool
}

func (q *scheduledQueue) Push(ctx context.Context, msgs ...*queue.Message) error {
	for _, msg := range msgs {
		select {
		case q.deliveries <- scheduledDelivery{ctx: ctx, msg: msg}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if q.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

type schedulingPlugin struct {
	fakePlugin
	registerApp *plugin.App
	bootApp     *plugin.App
	bootErr     error
}

func (p *schedulingPlugin) Register(ctx context.Context, app *plugin.App) (*plugin.Registration, error) {
	p.registerApp = app
	if err := app.ScheduleDispatch("0 0 1 1 *", "send-email", []byte(p.name+":register"), job.DispatchConfig{}, scheduler.JobConfig{Name: "send-email"}); err != nil {
		return nil, err
	}
	return &plugin.Registration{Jobs: []job.Job{dispatchJob{}}}, nil
}

func (p *schedulingPlugin) Boot(ctx context.Context, app *plugin.App) error {
	p.bootApp = app
	if err := app.ScheduleDispatch("0 0 1 1 *", "send-email", []byte(p.name+":boot"), job.DispatchConfig{}, scheduler.JobConfig{Name: "send-email"}); err != nil {
		return err
	}
	return p.bootErr
}

func TestPluginScheduler(t *testing.T) {
	app, _ := newMockApp(t, "")
	q := &scheduledQueue{Queue: app.queue, deliveries: make(chan scheduledDelivery, 1)}
	app.queue = q
	sc, err := scheduler.New()
	app.scheduler = sc
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sc.Shutdown()) })
	plugins := []*schedulingPlugin{
		{fakePlugin: fakePlugin{name: "first"}},
		{fakePlugin: fakePlugin{name: "second"}},
	}
	require.NoError(t, app.UsePlugin(plugins[0], plugins[1]))
	require.NoError(t, app.Setup(t.Context()))
	require.Len(t, app.scheduler.Jobs(), 2)
	require.NoError(t, app.Boot(t.Context()))
	require.Len(t, app.scheduler.Jobs(), 4)
	require.NoError(t, app.Boot(t.Context()))
	require.Len(t, app.scheduler.Jobs(), 4, "repeated Boot must not duplicate schedules")
	sc.Start()
	config := job.DispatchConfig{Delay: time.Second, VisibilityTimeout: 2 * time.Minute}
	for _, p := range plugins {
		for phase, pluginApp := range map[string]*plugin.App{"register": p.registerApp, "boot": p.bootApp} {
			require.NoError(t, pluginApp.ScheduleDispatch("0 0 1 1 *", "send-email", []byte(p.name+":"+phase+":later"), config, scheduler.JobConfig{Name: "send-email"}))
		}
	}
	require.Len(t, app.scheduler.Jobs(), 8)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	seen := make(map[string]bool)
	for _, scheduled := range app.scheduler.Jobs() {
		require.NoError(t, scheduled.RunNow())
		select {
		case delivery := <-q.deliveries:
			msg := delivery.msg
			require.NotEqual(t, uuid.Nil, scheduled.ID())
			require.Equal(t, "send-email", scheduled.Name())
			require.Contains(t, scheduled.Tags(), scheduler.NamespaceTag(msg.Namespace))
			key := string(msg.Payload)
			require.False(t, seen[key], "duplicate scheduled payload")
			seen[key] = true
			require.Contains(t, []string{"first", "second"}, msg.Namespace)
			require.Contains(t, []string{msg.Namespace + ":register", msg.Namespace + ":boot", msg.Namespace + ":register:later", msg.Namespace + ":boot:later"}, key)
			require.Equal(t, "send-email", msg.JobName)
			require.Equal(t, "mail", msg.QueueName)
			if key == msg.Namespace+":register" || key == msg.Namespace+":boot" {
				require.Zero(t, msg.Delay)
				require.Equal(t, time.Minute, msg.VisibilityTimeout)
			} else {
				require.Equal(t, config.Delay, msg.Delay)
				require.Equal(t, config.VisibilityTimeout, msg.VisibilityTimeout)
			}
		case <-ctx.Done():
			t.Fatal("scheduled dispatch did not reach the queue")
		}
	}
}

func TestSchedulerBootFailure(t *testing.T) {
	app, _ := newMockApp(t, "")
	sc, err := scheduler.New()
	app.scheduler = sc
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sc.Shutdown()) })
	bootErr := errors.New("plugin boot failed")
	p := &schedulingPlugin{fakePlugin: fakePlugin{name: "broken"}, bootErr: bootErr}
	require.NoError(t, app.UsePlugin(p))
	require.NoError(t, app.Setup(t.Context()))
	require.ErrorIs(t, app.Boot(t.Context()), bootErr)
	require.False(t, app.phase == phaseBooted)
}

func TestSchedulerShutdownCancelsDispatch(t *testing.T) {
	app, _ := newMockApp(t, "")
	q := &scheduledQueue{Queue: app.queue, deliveries: make(chan scheduledDelivery, 1), block: true}
	app.queue = q
	require.NoError(t, app.RegisterJob(dispatchJob{}))
	sc, err := scheduler.New()
	app.scheduler = sc
	require.NoError(t, err)
	// Cleanup also covers failures before the explicit shutdown below.
	shutdown := false
	defer func() {
		if !shutdown {
			require.NoError(t, sc.Shutdown())
		}
	}()
	err = app.ScheduleDispatch("invalid", "send-email", nil, job.DispatchConfig{}, scheduler.JobConfig{Name: "send-email"})
	require.ErrorIs(t, err, gocron.ErrCronJobParse)
	require.Empty(t, sc.Jobs())
	require.NoError(t, app.ScheduleDispatch("0 0 1 1 *", "send-email", nil, job.DispatchConfig{}, scheduler.JobConfig{Name: "send-email"}))
	sc.Start()
	require.NoError(t, sc.Jobs()[0].RunNow())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	select {
	case delivery := <-q.deliveries:
		require.Equal(t, hostAppNamespace, delivery.msg.Namespace)
		require.Equal(t, time.Minute, delivery.msg.VisibilityTimeout)
		shutdown = true
		require.NoError(t, sc.Shutdown())
		require.ErrorIs(t, delivery.ctx.Err(), context.Canceled)
	case <-ctx.Done():
		t.Fatal("scheduled dispatch did not reach the queue")
	}
}

func TestPluginSchedulerUnavailable(t *testing.T) {
	app := plugin.NewAppForPlugin(&plugin.Options{})
	err := app.ScheduleDispatch("0 0 1 1 *", "send-email", nil, job.DispatchConfig{}, scheduler.JobConfig{Name: "send-email"})
	require.ErrorIs(t, err, plugin.ErrSchedulerUnavailable)
	err = app.Schedule("0 0 1 1 *", func(context.Context) error { return nil }, scheduler.JobConfig{Name: "send-email"})
	require.ErrorIs(t, err, plugin.ErrSchedulerUnavailable)
}

func TestPluginSchedulingRequiresHostScheduler(t *testing.T) {
	app, _ := newMockApp(t, "")
	p := &schedulingPlugin{fakePlugin: fakePlugin{name: "missing-scheduler"}}
	require.NoError(t, app.UsePlugin(p))
	require.ErrorIs(t, app.Setup(t.Context()), ErrSchedulerUnavailable)
	require.Nil(t, app.scheduler)
}

type directSchedulingPlugin struct {
	fakePlugin
	runs chan string
}

func (p *directSchedulingPlugin) Register(ctx context.Context, app *plugin.App) (*plugin.Registration, error) {
	err := app.Schedule("0 0 1 1 *", func(ctx context.Context) error {
		select {
		case p.runs <- "register":
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, scheduler.JobConfig{Name: "register-callback"})
	return &plugin.Registration{}, err
}

func (p *directSchedulingPlugin) Boot(ctx context.Context, app *plugin.App) error {
	return app.Schedule("0 0 1 1 *", func(ctx context.Context) error {
		select {
		case p.runs <- "boot":
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, scheduler.JobConfig{Name: "boot-callback"})
}

func TestPluginDirectScheduling(t *testing.T) {
	base, _ := newMockApp(t, "")
	sc, err := scheduler.New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sc.Shutdown()) })

	app, err := New(&Options{
		Database: base.database, DatabaseDialect: base.dialect, Cache: base.cache,
		Logger: base.logger, Scheduler: sc,
	})
	require.NoError(t, err)
	p := &directSchedulingPlugin{fakePlugin: fakePlugin{name: "direct"}, runs: make(chan string, 2)}
	require.NoError(t, app.UsePlugin(p))
	require.NoError(t, app.Setup(t.Context()))
	require.NoError(t, app.Boot(t.Context()))
	require.Empty(t, app.Jobs(), "direct tasks need no job registration")
	sc.Start()
	for _, scheduled := range sc.Jobs() {
		require.NotEqual(t, uuid.Nil, scheduled.ID())
		require.Contains(t, []string{"register-callback", "boot-callback"}, scheduled.Name())
		require.Contains(t, scheduled.Tags(), scheduler.NamespaceTag("direct"))
		require.NoError(t, scheduled.RunNow())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	seen := make(map[string]bool)
	for range 2 {
		select {
		case phase := <-p.runs:
			seen[phase] = true
		case <-ctx.Done():
			t.Fatal("plugin direct callback did not run")
		}
	}
	require.Equal(t, map[string]bool{"register": true, "boot": true}, seen)
	require.Nil(t, app.queue)
}

func TestScheduleConfigurationAndNamespaceIsolation(t *testing.T) {
	app, _ := newMockApp(t, "")
	sc, err := scheduler.New()
	require.NoError(t, err)
	app.scheduler = sc
	t.Cleanup(func() { require.NoError(t, sc.Shutdown()) })
	first := &schedulingPlugin{fakePlugin: fakePlugin{name: "first"}}
	second := &schedulingPlugin{fakePlugin: fakePlugin{name: "second"}}
	require.NoError(t, app.UsePlugin(first, second))
	require.NoError(t, app.Setup(t.Context()))
	require.NoError(t, app.Boot(t.Context()))
	require.Len(t, first.registerApp.ScheduledJobs(), 2)
	require.Len(t, first.bootApp.ScheduledJobs(), 2)
	require.Len(t, second.registerApp.ScheduledJobs(), 2)
	require.Len(t, app.ScheduledJobs(), 4)

	task := func(context.Context) error { return nil }
	id := uuid.New()
	require.NoError(t, first.bootApp.Schedule("0 0 1 1 *", task, scheduler.JobConfig{
		ID: id, Name: "cleanup", Namespace: "second", Tags: []string{"maintenance"},
		Options: []gocron.JobOption{gocron.WithTags(scheduler.NamespaceTag("second"))},
	}))
	jobs := first.registerApp.ScheduledJobs()
	require.Len(t, jobs, 3)
	found := false
	for _, scheduled := range jobs {
		require.Contains(t, scheduled.Tags(), scheduler.NamespaceTag("first"))
		if scheduled.ID() == id {
			found = true
			require.Equal(t, "cleanup", scheduled.Name())
			require.Equal(t, []string{scheduler.NamespaceTag("first"), "maintenance"}, scheduled.Tags())
		}
	}
	require.True(t, found)
	require.ErrorIs(t, second.bootApp.RemoveScheduledJob(id), gocron.ErrJobNotFound)
	require.Len(t, first.bootApp.ScheduledJobs(), 3)
	require.NoError(t, first.registerApp.RemoveScheduledJob(id))
	require.ErrorIs(t, first.bootApp.RemoveScheduledJob(id), gocron.ErrJobNotFound)
	require.Len(t, first.bootApp.ScheduledJobs(), 2)

	dispatchID := uuid.New()
	require.NoError(t, first.bootApp.ScheduleDispatch("0 0 1 1 *", "send-email", nil, job.DispatchConfig{}, scheduler.JobConfig{
		ID: dispatchID, Name: "daily-email", Tags: []string{"daily"},
	}))
	require.Len(t, first.bootApp.ScheduledJobs(), 3)
	require.NoError(t, app.RemoveScheduledJob(dispatchID))

	hostID := uuid.New()
	require.NoError(t, app.Schedule("0 0 1 1 *", task, scheduler.JobConfig{ID: hostID, Name: "host-cleanup"}))
	require.NoError(t, app.ScheduleDispatch("0 0 1 1 *", "send-email", nil, job.DispatchConfig{}, scheduler.JobConfig{Name: "send-email"}))
	hostJobs := sc.JobsInNamespace(hostAppNamespace)
	require.Len(t, hostJobs, 2)
	for _, scheduled := range hostJobs {
		require.NotEqual(t, uuid.Nil, scheduled.ID())
		if scheduled.ID() == hostID {
			require.Equal(t, "host-cleanup", scheduled.Name())
		} else {
			require.Equal(t, "send-email", scheduled.Name())
		}
	}
	require.ErrorIs(t, first.bootApp.RemoveScheduledJob(hostID), gocron.ErrJobNotFound)
	require.NoError(t, app.RemoveScheduledJob(hostID))
}

func TestScheduleManagementUnavailable(t *testing.T) {
	app, _ := newMockApp(t, "")
	require.Empty(t, app.ScheduledJobs())
	require.ErrorIs(t, app.RemoveScheduledJob(uuid.New()), ErrSchedulerUnavailable)
	pluginApp := plugin.NewAppForPlugin(&plugin.Options{})
	require.Empty(t, pluginApp.ScheduledJobs())
	require.ErrorIs(t, pluginApp.RemoveScheduledJob(uuid.New()), plugin.ErrSchedulerUnavailable)
}

func TestSchedulingRejectsEmptyOwner(t *testing.T) {
	app, _ := newMockApp(t, "")
	sc, err := scheduler.New()
	require.NoError(t, err)
	app.scheduler = sc
	t.Cleanup(func() { require.NoError(t, sc.Shutdown()) })
	task := func(context.Context) error { return nil }
	require.ErrorIs(t, app.schedule("0 0 1 1 *", "", task, scheduler.JobConfig{Name: "send-email"}), scheduler.ErrEmptyNamespace)
	require.ErrorIs(t, app.scheduleDispatch("0 0 1 1 *", "", "send-email", nil, job.DispatchConfig{}, scheduler.JobConfig{Name: "send-email"}), scheduler.ErrEmptyNamespace)
	require.Empty(t, sc.Jobs())
}

func TestSchedulingRequiresName(t *testing.T) {
	app, _ := newMockApp(t, "")
	sc, err := scheduler.New()
	require.NoError(t, err)
	app.scheduler = sc
	t.Cleanup(func() { require.NoError(t, sc.Shutdown()) })
	task := func(context.Context) error { return nil }
	require.ErrorIs(t, app.Schedule("0 0 1 1 *", task, scheduler.JobConfig{}), scheduler.ErrEmptyName)
	require.ErrorIs(t, app.ScheduleDispatch("0 0 1 1 *", "send-email", nil, job.DispatchConfig{}, scheduler.JobConfig{}), scheduler.ErrEmptyName)
	require.ErrorIs(t, app.schedule("0 0 1 1 *", "mail", task, scheduler.JobConfig{}), scheduler.ErrEmptyName)
	require.ErrorIs(t, app.scheduleDispatch("0 0 1 1 *", "mail", "send-email", nil, job.DispatchConfig{}, scheduler.JobConfig{}), scheduler.ErrEmptyName)
	require.Empty(t, sc.Jobs())
}

func TestSchedulingOptionalID(t *testing.T) {
	app, _ := newMockApp(t, "")
	sc, err := scheduler.New()
	require.NoError(t, err)
	app.scheduler = sc
	t.Cleanup(func() { require.NoError(t, sc.Shutdown()) })
	task := func(context.Context) error { return nil }
	config := scheduler.JobConfig{Name: "cleanup"}
	require.NoError(t, app.Schedule("0 0 1 1 *", task, config))
	require.NoError(t, app.ScheduleDispatch("0 0 1 1 *", "send-email", nil, job.DispatchConfig{}, config))
	require.NoError(t, app.schedule("0 0 1 1 *", "mail", task, config))
	require.NoError(t, app.scheduleDispatch("0 0 1 1 *", "mail", "send-email", nil, job.DispatchConfig{}, config))
	jobs := sc.Jobs()
	require.Len(t, jobs, 4)
	seen := make(map[uuid.UUID]bool)
	for _, scheduled := range jobs {
		require.NotEqual(t, uuid.Nil, scheduled.ID())
		require.False(t, seen[scheduled.ID()])
		seen[scheduled.ID()] = true
	}
}

func TestScheduledDispatchReportsQueueFailure(t *testing.T) {
	a, _ := newMockApp(t, "postgres")
	sc, err := scheduler.New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sc.Shutdown()) })
	a.scheduler = sc
	cause := errors.New("enqueue failed")
	a.queue = &dispatchQueue{err: cause}
	require.NoError(t, a.RegisterJob(defaultDispatchJob{}))
	result := make(chan error, 1)
	require.NoError(t, a.ScheduleDispatch("0 0 1 1 *", "send-email", nil, job.DispatchConfig{}, scheduler.JobConfig{Name: "dispatch-failure", Options: []gocron.JobOption{gocron.WithEventListeners(
		gocron.AfterJobRuns(func(uuid.UUID, string) { result <- nil }),
		gocron.AfterJobRunsWithError(func(_ uuid.UUID, _ string, err error) { result <- err }),
	)}}))
	sc.Start()
	require.NoError(t, a.ScheduledJobs()[0].RunNow())
	select {
	case got := <-result:
		require.ErrorIs(t, got, cause)
	case <-time.After(3 * time.Second):
		t.Fatal("missing scheduled dispatch result")
	}
}

// lockScopeQueue gates enqueueing while retaining the existing delivery driver.
type lockScopeQueue struct {
	// Queue owns message delivery, visibility, and settlement leases.
	queue.Queue
	// entered acknowledges a pending enqueue operation.
	entered chan struct{}
	// proceed allows one enqueue to complete.
	proceed chan struct{}
}

// Push holds the scheduled callback until the test permits enqueue completion.
func (q *lockScopeQueue) Push(ctx context.Context, messages ...*queue.Message) error {
	select {
	case q.entered <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-q.proceed:
	case <-ctx.Done():
		return ctx.Err()
	}
	return q.Queue.Push(ctx, messages...)
}

// TestScheduledDispatchCacheLockScope proves locks span enqueueing and release
// before worker execution, which continues using queue delivery visibility leases.
func TestScheduledDispatchCacheLockScope(t *testing.T) {
	a, _ := newMockApp(t, "")
	backend := memoryqueue.New(memoryqueue.WithPollingTimeout(0))
	q := &lockScopeQueue{Queue: backend, entered: make(chan struct{}, 2), proceed: make(chan struct{}, 2)}
	a.queue = q
	calls := 0
	require.NoError(t, a.RegisterJob(&workerJob{name: "protected", handle: func(ctx context.Context, scope *job.App, _ []byte) error { calls++; return scope.ExtendVisibility(ctx) }}))
	sc, err := scheduler.New()
	require.NoError(t, err)
	a.scheduler = sc
	defer func() { require.NoError(t, sc.Shutdown()) }()
	completed := make(chan error, 4)
	config := scheduler.JobConfig{Name: "enqueue", Lock: &scheduler.LockConfig{Cache: a.cache, TTL: time.Minute}, Options: []gocron.JobOption{gocron.WithEventListeners(
		gocron.AfterJobRuns(func(uuid.UUID, string) { completed <- nil }),
		gocron.AfterJobRunsWithError(func(_ uuid.UUID, _ string, err error) { completed <- err }),
	)}}
	require.NoError(t, a.ScheduleDispatch("0 0 1 1 *", "protected", nil, job.DispatchConfig{}, config))
	require.NoError(t, a.ScheduleDispatch("0 0 1 1 *", "protected", nil, job.DispatchConfig{}, config))
	sc.Start()
	jobs := sc.Jobs()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	receive := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	result := func() error {
		select {
		case err := <-completed:
			return err
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return ctx.Err()
		}
	}
	require.NoError(t, jobs[0].RunNow())
	receive(q.entered)
	require.NoError(t, jobs[1].RunNow())
	require.ErrorIs(t, result(), cache.ErrLockHeld)
	q.proceed <- struct{}{}
	require.NoError(t, result())
	// The same occurrence can enqueue again after release: this is overlap exclusion.
	require.NoError(t, jobs[1].RunNow())
	receive(q.entered)
	q.proceed <- struct{}{}
	require.NoError(t, result())
	for range 2 {
		messages, err := backend.Pop(ctx, "default", 1)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		a.processMessage(ctx, messages[0])
	}
	require.Equal(t, 2, calls)
	_, err = backend.Pop(ctx, "default", 1)
	require.ErrorIs(t, err, queue.ErrEmpty)
}
