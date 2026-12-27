package app

import (
	"context"
	"fmt"
	"testing"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/go-hypercube/go-hypercube/session"
	"github.com/stretchr/testify/require"
)

// TestOptionalProviderCombinations verifies independent omission throughout the lifecycle.
func TestOptionalProviderCombinations(t *testing.T) {
	for _, sql := range []bool{false, true} {
		for _, cached := range []bool{false, true} {
			for _, queued := range []bool{false, true} {
				t.Run(fmt.Sprintf("sql=%t/cache=%t/queue=%t", sql, cached, queued), func(t *testing.T) {
					configure := func(o *Options) {
						if !cached {
							o.Cache = nil
							o.Config = newFakeConfig(map[string]string{"SESSION_LIFETIME": "invalid"})
						}
						if !queued {
							o.Queue = nil
						}
					}
					var a *App
					if sql {
						a, _ = newMockApp(t, "", configure)
					} else {
						a = newSQLFreeApp(t, configure)
					}
					for range 2 {
						require.Equal(t, !cached, a.Cache() == nil)
						require.Equal(t, !cached, a.Sessions() == nil)
						require.Equal(t, !queued, a.queue == nil)
						require.NoError(t, a.Setup(t.Context()))
						require.NoError(t, a.Boot(t.Context()))
					}
					require.NoError(t, a.Shutdown(t.Context()))
					require.NoError(t, a.Shutdown(t.Context()))
				})
			}
		}
	}
}

// TestQueueFreeOperations rejects queue work synchronously without mutating registries.
func TestQueueFreeOperations(t *testing.T) {
	a := newSQLFreeApp(t, func(o *Options) { o.Queue = nil; o.Cache = nil })
	require.NoError(t, a.RegisterJob())
	require.ErrorIs(t, a.RegisterJob(dispatchJob{}, dispatchJob{}), queue.ErrQueueRequired)
	require.Empty(t, a.Jobs())
	for _, err := range []error{a.Dispatch(t.Context(), "unknown", nil, job.DispatchConfig{}), a.ValidateDispatch("unknown", job.DispatchRequirements{})} {
		require.ErrorIs(t, err, queue.ErrQueueRequired)
		require.ErrorIs(t, err, job.ErrDispatchUnavailable)
	}
	require.ErrorIs(t, a.Worker(t.Context(), WorkerOptions{}), queue.ErrQueueRequired)
	sc, err := scheduler.New()
	require.NoError(t, err)
	defer func() { require.NoError(t, sc.Shutdown()) }()
	a.scheduler = sc
	require.ErrorIs(t, a.ScheduleDispatch("0 0 1 1 *", "unknown", nil, job.DispatchConfig{}, scheduler.JobConfig{}), queue.ErrQueueRequired)
	require.Empty(t, sc.Jobs())
}

// TestInvalidInjectedProviders preserves shared dependency identities.
func TestInvalidInjectedProviders(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*Options)
		cause  error
	}{
		{"cache", func(o *Options) { o.Cache = (*sqlFreeNilCache)(nil) }, cache.ErrCacheRequired},
		{"queue", func(o *Options) { o.Queue = (*workerQueue)(nil) }, queue.ErrQueueRequired},
		{"session", func(o *Options) { o.Sessions = &session.Provider{} }, session.ErrInvalidOptions},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := sqlFreeOptions()
			test.change(o)
			a, err := New(o)
			require.Nil(t, a)
			require.ErrorIs(t, err, test.cause)
		})
	}
}

// TestDependencyFailuresRetainLifecycleSemantics checks both callback phases and cancellation cleanup.
func TestDependencyFailuresRetainLifecycleSemantics(t *testing.T) {
	for _, cause := range []error{cache.ErrCacheRequired, queue.ErrQueueRequired} {
		for _, phase := range []string{"register", "boot"} {
			t.Run(cause.Error()+phase, func(t *testing.T) {
				a, _ := newMockApp(t, "")
				var calls []string
				first := &lifecyclePlugin{fakePlugin: fakePlugin{name: "first"}, events: &calls}
				second := &lifecyclePlugin{fakePlugin: fakePlugin{name: "second"}, events: &calls}
				if phase == "register" {
					second.registerErr = cause
				} else {
					second.bootErr = cause
				}
				require.NoError(t, a.UsePlugin(first, second))
				err := a.Setup(t.Context())
				if phase == "boot" {
					require.NoError(t, err)
					err = a.Boot(t.Context())
				}
				require.ErrorIs(t, err, cause)
				require.Equal(t, []string{"shutdown:second", "shutdown:first"}, calls[len(calls)-2:])
				require.ErrorIs(t, a.Setup(t.Context()), ErrStartupFailed)
				require.ErrorIs(t, a.Boot(t.Context()), cause)
				count := len(calls)
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				require.ErrorIs(t, a.Shutdown(ctx), context.Canceled)
				require.NoError(t, a.Shutdown(t.Context()))
				require.Len(t, calls, count)
			})
		}
	}
}

// declaringProvidersPlugin exposes pure shared-provider requirements.
type declaringProvidersPlugin struct {
	sqlRequirementPlugin
	// cached and queued select shared dependencies.
	cached, queued bool
}

// RequiresCache reports cache use without entering registration.
func (p *declaringProvidersPlugin) RequiresCache() bool { return p.cached }

// RequiresQueue reports queue use without entering registration.
func (p *declaringProvidersPlugin) RequiresQueue() bool { return p.queued }

// TestProviderDeclarationsPrecedeAllCallbacks ensures no plugin begins before preflight succeeds.
func TestProviderDeclarationsPrecedeAllCallbacks(t *testing.T) {
	for _, cached := range []bool{false, true} {
		t.Run(fmt.Sprint(cached), func(t *testing.T) {
			a := newSQLFreeApp(t, func(o *Options) { o.Cache = nil; o.Queue = nil })
			var calls []string
			first := &sqlRequirementPlugin{fakePlugin: fakePlugin{name: "first"}, calls: &calls, registration: &plugin.Registration{}}
			second := &declaringProvidersPlugin{sqlRequirementPlugin: sqlRequirementPlugin{fakePlugin: fakePlugin{name: "second"}, calls: &calls, registration: &plugin.Registration{}}, cached: cached, queued: !cached}
			require.NoError(t, a.UsePlugin(first, second))
			cause := queue.ErrQueueRequired
			if cached {
				cause = cache.ErrCacheRequired
			}
			require.ErrorIs(t, a.Setup(t.Context()), cause)
			require.Empty(t, calls)
			require.ErrorIs(t, a.Boot(t.Context()), ErrStartupFailed)
		})
	}
}

// mutableSessionStore lets a caller-owned dependency fail validation after construction.
type mutableSessionStore struct {
	session.Store
	// err is the current external validation failure.
	err error
}

// Validate preserves the external failure identity.
func (s *mutableSessionStore) Validate() error { return s.err }

// TestSessionValidationRetainsExternalErrors checks injected dependency failures survive wrapping.
func TestSessionValidationRetainsExternalErrors(t *testing.T) {
	store := &mutableSessionStore{}
	provider, err := session.New(session.Options{Store: store})
	require.NoError(t, err)
	cause := fmt.Errorf("external store failure")
	store.err = cause
	o := sqlFreeOptions()
	o.Sessions = provider
	a, err := New(o)
	require.Nil(t, a)
	require.ErrorIs(t, err, cause)
}
