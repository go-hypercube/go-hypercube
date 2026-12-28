package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/go-hypercube/go-hypercube/plugin"

	"github.com/go-hypercube/go-hypercube/health"
	"github.com/stretchr/testify/require"
)

// TestHealthLifecycle verifies optional dependencies and sticky draining.
func TestHealthLifecycle(t *testing.T) {
	calls := 0
	a := newHealthApp(t, func(o *Options) {
		o.Health.Checks = []health.Check{{Name: "custom", Run: func(context.Context) error { calls++; return nil }}}
	})
	require.Equal(t, health.Healthy, a.Liveness().Status)
	require.Equal(t, "starting", a.Readiness(t.Context()).Reason)
	require.NoError(t, a.Setup(t.Context()))
	require.Equal(t, "starting", a.Readiness(t.Context()).Reason)
	require.NoError(t, a.Boot(t.Context()))
	require.Equal(t, health.Healthy, a.Readiness(t.Context()).Status)
	require.Equal(t, 1, calls)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, a.Shutdown(canceled), context.Canceled)
	require.Equal(t, health.Healthy, a.Readiness(t.Context()).Status)
	a.MarkUnready()
	a.MarkUnready()
	require.NoError(t, a.Boot(t.Context()))
	require.Equal(t, "draining", a.Readiness(t.Context()).Reason)
	require.Equal(t, health.Healthy, a.Liveness().Status)
	require.Equal(t, 2, calls)
	require.NoError(t, a.Shutdown(t.Context()))
	require.Equal(t, "stopped", a.Liveness().Reason)
}

// TestHealthReadinessDuringDrain rejects a late successful callback.
func TestHealthReadinessDuringDrain(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	a := newHealthApp(t, func(o *Options) {
		o.Health.Checks = []health.Check{{Name: "wait", Run: func(ctx context.Context) error {
			close(entered)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}}
	})
	require.NoError(t, a.Setup(t.Context()))
	require.NoError(t, a.Boot(t.Context()))
	done := make(chan health.Report, 1)
	go func() { done <- a.Readiness(t.Context()) }()
	<-entered
	a.MarkUnready()
	close(release)
	require.Equal(t, "draining", (<-done).Reason)
}

// TestHealthStartupFailure covers terminal boot failures.
func TestHealthStartupFailure(t *testing.T) {
	a := newHealthApp(t)
	require.NoError(t, a.UsePlugin(&healthFailurePlugin{fakePlugin: fakePlugin{name: "fail"}}))
	require.NoError(t, a.Setup(t.Context()))
	require.Error(t, a.Boot(t.Context()))
	require.Equal(t, "startup_failed", a.Liveness().Reason)
	require.Equal(t, "startup_failed", a.Readiness(t.Context()).Reason)
}

// TestHealthOptionsValidation rejects bad registrations during construction.
func TestHealthOptionsValidation(t *testing.T) {
	o := &Options{Config: newFakeConfig(nil), Logger: slog.Default()}
	o.Health.Timeout = -1
	_, err := New(o)
	require.ErrorIs(t, err, health.ErrInvalidOptions)
}

// TestHealthConcurrentReads verifies synchronized lifecycle snapshots.
func TestHealthConcurrentReads(t *testing.T) {
	a := newHealthApp(t)
	require.NoError(t, a.Setup(t.Context()))
	require.NoError(t, a.Boot(t.Context()))
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { a.Readiness(t.Context()); a.Liveness(); a.MarkUnready() })
	}
	wg.Wait()
	require.NoError(t, a.Shutdown(t.Context()))
}

// healthBootPlugin lets tests hold boot until the owner releases it.
type healthBootPlugin struct {
	// fakePlugin supplies registration and identity.
	fakePlugin
	// entered signals that Boot has started.
	entered chan struct{}
	// release lets Boot complete.
	release chan struct{}
}

// Boot waits for owner release or cancellation.
func (p *healthBootPlugin) Boot(ctx context.Context, _ *plugin.App) error {
	close(p.entered)
	select {
	case <-p.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestHealthShutdownWaitingForBoot closes readiness before waiting on startup.
func TestHealthShutdownWaitingForBoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newHealthApp(t)
		p := &healthBootPlugin{fakePlugin: fakePlugin{name: "wait"}, entered: make(chan struct{}), release: make(chan struct{})}
		require.NoError(t, a.UsePlugin(p))
		require.NoError(t, a.Setup(t.Context()))
		boot, shutdown := make(chan error, 1), make(chan error, 1)
		go func() { boot <- a.Boot(t.Context()) }()
		<-p.entered
		require.Equal(t, "starting", a.Readiness(t.Context()).Reason)
		require.Equal(t, health.Healthy, a.Liveness().Status)
		go func() { shutdown <- a.Shutdown(t.Context()) }()
		synctest.Wait()
		require.Equal(t, "draining", a.Readiness(t.Context()).Reason)
		close(p.release)
		require.NoError(t, <-boot)
		require.NoError(t, <-shutdown)
		require.Equal(t, "stopped", a.Readiness(t.Context()).Reason)
	})
}

// newHealthApp creates a provider-free app and owns its cleanup.
func newHealthApp(t *testing.T, configure ...func(*Options)) *App {
	t.Helper()
	o := &Options{Config: newFakeConfig(nil), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, fn := range configure {
		fn(o)
	}
	a, err := New(o)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Shutdown(context.Background())) })
	return a
}

// healthFailurePlugin fails boot without declaring SQL components.
type healthFailurePlugin struct {
	// fakePlugin supplies registration and identity.
	fakePlugin
}

// Boot scripts a terminal dependency failure.
func (*healthFailurePlugin) Boot(context.Context, *plugin.App) error { return errors.New("SECRET") }
