package app

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/stretchr/testify/require"
)

// customEvent proves cross-plugin payload delivery through scoped clients.
type customEvent struct{ Value string }

// observingPlugin exercises subscription ownership during resource cleanup.
type observingPlugin struct {
	// register installs callbacks during registration.
	register func(*plugin.App) error
	// boot permits exercising boot failure and panic paths.
	boot func() error
	// shutdown checks that callbacks have stopped before resource cleanup.
	shutdown func() error
}

// Name identifies this test plugin's namespace.
func (p *observingPlugin) Name() string { return "observer" }

// Version satisfies the plugin version contract.
func (p *observingPlugin) Version() string { return "v0.1.0" }

// Dependencies has no prerequisites for this fixture.
func (p *observingPlugin) Dependencies() []plugin.DependencyDesc { return nil }

// Register delegates optional subscription setup to the test.
func (p *observingPlugin) Register(_ context.Context, a *plugin.App) (*plugin.Registration, error) {
	if p.register != nil {
		if err := p.register(a); err != nil {
			return nil, err
		}
	}
	return &plugin.Registration{}, nil
}

// Boot leaves the fixture ready without background work.
func (p *observingPlugin) Boot(context.Context, *plugin.App) error {
	if p.boot != nil {
		return p.boot()
	}
	return nil
}

// Shutdown delegates resource cleanup to the test.
func (p *observingPlugin) Shutdown(context.Context, *plugin.App) error {
	if p.shutdown != nil {
		return p.shutdown()
	}
	return nil
}

// TestEventsScopeAndLifecycle verifies startup ordering, scope wiring and teardown.
func TestEventsScopeAndLifecycle(t *testing.T) {
	a, _ := newMockApp(t, "")
	var lifecycle []LifecycleEvent
	var pluginEvents []plugin.LifecycleEvent
	var custom []customEvent
	_, err := event.Subscribe[LifecycleEvent](a.Events(), event.ListenerOptions{Name: "lifecycle"}, func(_ context.Context, e LifecycleEvent) error { lifecycle = append(lifecycle, e); return nil })
	require.NoError(t, err)
	_, err = event.Subscribe[plugin.LifecycleEvent](a.Events(), event.ListenerOptions{Name: "plugins"}, func(_ context.Context, e plugin.LifecycleEvent) error {
		pluginEvents = append(pluginEvents, e)
		return nil
	})
	require.NoError(t, err)
	p := &observingPlugin{register: func(scope *plugin.App) error {
		_, e := event.Subscribe[customEvent](scope.Events, event.ListenerOptions{Name: "custom"}, func(_ context.Context, e customEvent) error { custom = append(custom, e); return nil })
		return e
	}, shutdown: func() error { require.Equal(t, []customEvent{{"hello"}}, custom); return nil }}
	require.NoError(t, a.UsePlugin(p))
	require.NoError(t, a.Setup(t.Context()))
	require.NoError(t, a.Setup(t.Context()))
	require.NoError(t, a.Boot(t.Context()))
	require.NoError(t, a.Events().Publish(t.Context(), customEvent{"hello"}))
	require.NoError(t, a.Shutdown(t.Context()))
	require.NoError(t, a.Shutdown(t.Context()))
	require.Len(t, lifecycle, 6)
	require.Len(t, pluginEvents, 6)
	for i := 0; i < 6; i += 2 {
		require.Equal(t, event.Started, lifecycle[i].Status)
		require.Equal(t, event.Completed, lifecycle[i+1].Status)
		require.Equal(t, lifecycle[i].ID, lifecycle[i+1].ID)
	}
	require.ErrorIs(t, a.Events().Publish(t.Context(), customEvent{}), event.ErrClosed)
}

// TestStartupFailureClosesObservers verifies partial registration teardown and final events.
func TestStartupFailureClosesObservers(t *testing.T) {
	a, _ := newMockApp(t, "")
	var events []LifecycleEvent
	_, err := event.Subscribe[LifecycleEvent](a.Events(), event.ListenerOptions{Name: "startup"}, func(_ context.Context, e LifecycleEvent) error { events = append(events, e); return nil })
	require.NoError(t, err)
	cause := errors.New("registration failed")
	require.NoError(t, a.UsePlugin(&observingPlugin{register: func(*plugin.App) error { return cause }}))
	require.ErrorIs(t, a.Setup(t.Context()), cause)
	require.Len(t, events, 2)
	require.Equal(t, event.Failed, events[1].Status)
	require.ErrorIs(t, a.Events().Publish(t.Context(), customEvent{}), event.ErrClosed)
}

// TestUncooperativeObserverPreventsUnsafePluginCleanup verifies bounded teardown.
func TestUncooperativeObserverPreventsUnsafePluginCleanup(t *testing.T) {
	a, _ := newMockApp(t, "")
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		cleaned := false
		require.NoError(t, a.UsePlugin(&observingPlugin{register: func(scope *plugin.App) error {
			_, err := event.Subscribe[customEvent](scope.Events, event.ListenerOptions{Name: "stuck"}, func(context.Context, customEvent) error { close(started); <-release; return nil })
			return err
		}, shutdown: func() error { cleaned = true; return nil }}))
		require.NoError(t, a.Setup(t.Context()))
		require.NoError(t, a.Events().Publish(t.Context(), customEvent{}))
		<-started
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		require.ErrorIs(t, a.Shutdown(ctx), context.DeadlineExceeded)
		require.False(t, cleaned)
		close(release)
		require.NoError(t, a.events.Close(t.Context()))
	})
}

// TestLifecyclePanicFinalizesObservers verifies panic values survive terminal cleanup.
func TestLifecyclePanicFinalizesObservers(t *testing.T) {
	for _, phase := range []string{"register", "boot", "shutdown"} {
		t.Run(phase, func(t *testing.T) {
			a, _ := newMockApp(t, "")
			var received []LifecycleEvent
			_, err := event.Subscribe[LifecycleEvent](a.Events(), event.ListenerOptions{Name: "panics"}, func(_ context.Context, e LifecycleEvent) error { received = append(received, e); return nil })
			require.NoError(t, err)
			t.Cleanup(func() { _ = a.events.Close(context.Background()) })
			cleaned := false
			panicValue := &struct{ phase string }{phase}
			p := &observingPlugin{shutdown: func() error {
				cleaned = true
				if phase == "shutdown" {
					panic(panicValue)
				}
				return nil
			}}
			if phase == "register" {
				p.register = func(*plugin.App) error { panic(panicValue) }
			}
			if phase == "boot" {
				p.boot = func() error { panic(panicValue) }
			}
			require.NoError(t, a.UsePlugin(p))
			if phase != "register" {
				require.NoError(t, a.Setup(t.Context()))
			}
			if phase == "shutdown" {
				require.NoError(t, a.Boot(t.Context()))
			}
			require.PanicsWithValue(t, panicValue, func() {
				switch phase {
				case "register":
					_ = a.Setup(t.Context())
				case "boot":
					_ = a.Boot(t.Context())
				case "shutdown":
					_ = a.Shutdown(t.Context())
				}
			})
			require.ErrorIs(t, a.Events().Publish(t.Context(), customEvent{}), event.ErrClosed)
			require.True(t, cleaned)
			require.Equal(t, event.Failed, received[len(received)-1].Status)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			require.NotErrorIs(t, a.Shutdown(ctx), context.DeadlineExceeded)
		})
	}
}

// TestStartupFailureRetainsCleanupPanic keeps a cleanup panic from masking startup failure.
func TestStartupFailureRetainsCleanupPanic(t *testing.T) {
	a, _ := newMockApp(t, "")
	cause := errors.New("registration failed")
	require.NoError(t, a.UsePlugin(&observingPlugin{
		register: func(*plugin.App) error { return cause },
		shutdown: func() error { panic("cleanup failed") },
	}))
	err := a.Setup(t.Context())
	require.ErrorIs(t, err, cause)
	require.ErrorContains(t, err, "cleanup failed")
	require.ErrorIs(t, a.Events().Publish(t.Context(), customEvent{}), event.ErrClosed)
}
