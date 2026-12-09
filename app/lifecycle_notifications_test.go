package app

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/stretchr/testify/require"
)

// TestStartupCompletionFollowsCommit checks state when the completion snapshot is
// constructed, before any asynchronous listener can receive it.
func TestStartupCompletionFollowsCommit(t *testing.T) {
	for _, tt := range []struct {
		name string
		from lifecyclePhase
		to   lifecyclePhase
	}{{"setup", phaseSettingUp, phaseSetup}, {"boot", phaseBooting, phaseBooted}} {
		t.Run(tt.name, func(t *testing.T) {
			a, _ := newMockApp(t, "")
			if tt.name == "boot" {
				require.NoError(t, a.Setup(t.Context()))
			}
			run, err := a.beginLifecycle(t.Context(), tt.from)
			require.NoError(t, err)
			require.True(t, run)
			done := a.phaseDone
			completed := false
			action := observation.Begin(t.Context(), a.Events(), tt.name, func(op event.Operation) any {
				if op.Status != event.Completed {
					return LifecycleEvent{Operation: op}
				}
				completed = true
				a.stateMu.Lock()
				phase := a.phase
				a.stateMu.Unlock()
				require.Equal(t, tt.to, phase)
				require.NoError(t, a.SeedAll(t.Context(), false))
				return LifecycleEvent{Operation: op}
			})
			a.finishStartup(t.Context(), tt.to, action)
			require.True(t, completed)
			select {
			case <-done:
			default:
				t.Fatal("lifecycle waiters were not released")
			}
			require.NoError(t, a.Shutdown(t.Context()))
		})
	}
}

// TestShutdownCompletionWaitsForHostDrain prevents success from becoming visible
// while a host listener can still exhaust the shutdown budget.
func TestShutdownCompletionWaitsForHostDrain(t *testing.T) {
	for _, cooperative := range []bool{true, false} {
		name := "cooperative"
		if !cooperative {
			name = "uncooperative"
		}
		t.Run(name, func(t *testing.T) {
			a, _ := newMockApp(t, "")
			synctest.Test(t, func(t *testing.T) {
				started, release := make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				_, err := event.Subscribe[customEvent](a.Events(), event.ListenerOptions{Name: "slow", Timeout: time.Hour}, func(ctx context.Context, _ customEvent) error {
					close(started)
					if cooperative {
						<-ctx.Done()
						return ctx.Err()
					}
					<-release
					return nil
				})
				require.NoError(t, err)
				terminal := make(chan LifecycleEvent, 2)
				_, err = event.Subscribe[LifecycleEvent](a.Events(), event.ListenerOptions{Name: "shutdown"}, func(_ context.Context, e LifecycleEvent) error {
					if e.Action == "shutdown" && e.Status != event.Started {
						terminal <- e
					}
					return nil
				})
				require.NoError(t, err)
				require.NoError(t, a.Setup(t.Context()))
				require.NoError(t, a.Events().Publish(t.Context(), customEvent{}))
				<-started
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				finished := make(chan error, 1)
				go func() { finished <- a.Shutdown(ctx) }()
				synctest.Wait()
				early := len(terminal)
				require.ErrorIs(t, <-finished, context.DeadlineExceeded)
				unblock()
				require.NoError(t, a.events.Close(t.Context()))
				require.Zero(t, early, "shutdown finalized before the host listener drained")
				close(terminal)
				for e := range terminal {
					require.Equal(t, event.Failed, e.Status)
					require.Contains(t, e.Error, context.DeadlineExceeded.Error())
				}
				require.ErrorIs(t, a.Shutdown(t.Context()), context.DeadlineExceeded)
			})
		})
	}
}
