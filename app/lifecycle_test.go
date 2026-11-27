package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/stretchr/testify/require"
)

type lifecyclePlugin struct {
	fakePlugin
	events          *[]string
	registerErr     error
	bootErr         error
	shutdownErr     error
	nilRegistration bool
	registerCancel  context.CancelFunc
}

func (p *lifecyclePlugin) Register(ctx context.Context, _ *plugin.App) (*plugin.Registration, error) {
	*p.events = append(*p.events, "register:"+p.name)
	if p.registerCancel != nil {
		p.registerCancel()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.nilRegistration {
		return nil, nil
	}
	return &plugin.Registration{Migrations: []*migration.Migration{{MigrationName: "001"}}}, p.registerErr
}

func (p *lifecyclePlugin) Boot(ctx context.Context, _ *plugin.App) error {
	*p.events = append(*p.events, "boot:"+p.name)
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.bootErr
}

func (p *lifecyclePlugin) Shutdown(ctx context.Context, _ *plugin.App) error {
	*p.events = append(*p.events, "shutdown:"+p.name)
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("cleanup context has no deadline")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.shutdownErr
}

func TestFailedStartupIsTerminalAndCleansUp(t *testing.T) {
	for _, phase := range []string{"register", "boot", "nil-registration"} {
		t.Run(phase, func(t *testing.T) {
			app, _ := newMockApp(t, "postgres")
			var events []string
			first := &lifecyclePlugin{fakePlugin: fakePlugin{name: "first"}, events: &events}
			second := &lifecyclePlugin{fakePlugin: fakePlugin{name: "second", deps: []plugin.DependencyDesc{{ID: "first"}}}, events: &events}
			cause := errors.New("temporary failure")
			switch phase {
			case "register":
				second.registerErr = cause
			case "boot":
				second.bootErr = cause
			case "nil-registration":
				second.nilRegistration = true
				cause = ErrInvalidRegistration
			}
			require.NoError(t, app.UsePlugin(second, first))
			err := app.Setup(t.Context())
			if phase == "boot" {
				require.NoError(t, err)
				err = app.Boot(t.Context())
			}
			require.ErrorIs(t, err, cause)
			require.Equal(t, []string{"shutdown:second", "shutdown:first"}, events[len(events)-2:])
			count := len(events)
			require.ErrorIs(t, app.Setup(t.Context()), ErrStartupFailed)
			require.ErrorIs(t, app.Boot(t.Context()), ErrStartupFailed)
			require.ErrorIs(t, app.Setup(t.Context()), cause)
			require.NoError(t, app.Shutdown(t.Context()))
			require.Len(t, events, count)
		})
	}
}

func TestShutdownContinuesAfterErrorAndIsIdempotent(t *testing.T) {
	app, _ := newMockApp(t, "postgres")
	var events []string
	cause := errors.New("cleanup failure")
	first := &lifecyclePlugin{fakePlugin: fakePlugin{name: "first"}, events: &events}
	second := &lifecyclePlugin{fakePlugin: fakePlugin{name: "second", deps: []plugin.DependencyDesc{{ID: "first"}}}, events: &events, shutdownErr: cause}
	require.NoError(t, app.UsePlugin(second, first))
	require.NoError(t, app.Setup(t.Context()))
	require.NoError(t, app.Boot(t.Context()))
	require.ErrorIs(t, app.Shutdown(t.Context()), cause)
	require.Equal(t, []string{"register:first", "register:second", "boot:first", "boot:second", "shutdown:second", "shutdown:first"}, events)
	require.ErrorIs(t, app.Shutdown(t.Context()), cause)
	require.Len(t, events, 6)
	require.ErrorIs(t, app.Setup(t.Context()), ErrShutdown)
	require.ErrorIs(t, app.Boot(t.Context()), ErrShutdown)
}

func TestCanceledStartup(t *testing.T) {
	app, _ := newMockApp(t, "postgres")
	var events []string
	require.NoError(t, app.UsePlugin(&lifecyclePlugin{fakePlugin: fakePlugin{name: "first"}, events: &events}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, app.Setup(ctx), context.Canceled)
	require.Empty(t, events)
}

func TestTerminalInstanceRejectsExecution(t *testing.T) {
	app, _ := newMockApp(t, "postgres")
	require.NoError(t, app.Shutdown(t.Context()))
	_, err := app.RunCommand(t.Context(), "owner", "unused")
	require.ErrorIs(t, err, ErrShutdown)
	require.ErrorIs(t, app.Dispatch(t.Context(), "unused", nil, job.DispatchConfig{}), ErrShutdown)
	require.ErrorIs(t, app.Worker(t.Context(), WorkerOptions{QueueName: "default"}), ErrShutdown)
	require.ErrorIs(t, app.RegisterMigration(&migration.Migration{MigrationName: "001"}), ErrShutdown)
	require.ErrorIs(t, app.UsePlugin(&fakePlugin{name: "unused"}), ErrShutdown)
}

func TestStartupCancellationUsesFreshCleanupContext(t *testing.T) {
	app, _ := newMockApp(t, "postgres")
	var events []string
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := &lifecyclePlugin{fakePlugin: fakePlugin{name: "first"}, events: &events, registerCancel: cancel}
	require.NoError(t, app.UsePlugin(p))
	err := app.Setup(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, []string{"register:first", "shutdown:first"}, events)
	require.NoError(t, app.Shutdown(t.Context())) // Cleanup didn't inherit cancellation.
}

func TestConcurrentShutdownCallsCleanUpOnce(t *testing.T) {
	app, _ := newMockApp(t, "postgres")
	var events []string
	require.NoError(t, app.UsePlugin(&lifecyclePlugin{fakePlugin: fakePlugin{name: "first"}, events: &events}))
	require.NoError(t, app.Setup(t.Context()))
	results := make(chan error, 8)
	for range 8 {
		go func() { results <- app.Shutdown(t.Context()) }()
	}
	for range 8 {
		require.NoError(t, <-results)
	}
	require.Equal(t, []string{"register:first", "shutdown:first"}, events)
}

type blockingRegistrationPlugin struct {
	fakePlugin
	entered chan struct{}
	release chan struct{}
}

func (p *blockingRegistrationPlugin) Register(ctx context.Context, _ *plugin.App) (*plugin.Registration, error) {
	close(p.entered)
	select {
	case <-p.release:
		return &plugin.Registration{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestLifecycleWaitHonorsCancellation(t *testing.T) {
	a, _ := newMockApp(t, "postgres")
	p := &blockingRegistrationPlugin{fakePlugin: fakePlugin{name: "blocking"}, entered: make(chan struct{}), release: make(chan struct{})}
	require.NoError(t, a.UsePlugin(p))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- a.Setup(ctx) }()
	<-p.entered
	canceled, stop := context.WithCancel(ctx)
	stop()
	require.ErrorIs(t, a.Shutdown(canceled), context.Canceled)
	require.ErrorIs(t, a.Boot(canceled), context.Canceled)
	require.ErrorIs(t, a.RegisterJob(defaultDispatchJob{}), ErrRegistryFrozen)
	select {
	case err := <-result:
		t.Fatalf("canceled lifecycle call waited for active registration to end: %v", err)
	default:
	}
	close(p.release)
	require.NoError(t, <-result)
	require.NoError(t, a.Shutdown(t.Context()))
}
