package apptest

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/go-hypercube/go-hypercube/session"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	memoryqueue "github.com/go-hypercube/hypercube-queue-memory"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// TestDefaultsAndParallelIsolation catches reused apps, maps, cache storage, sessions, or queues.
func TestDefaultsAndParallelIsolation(t *testing.T) {
	for range 4 {
		t.Run("isolated", func(t *testing.T) {
			t.Parallel()
			h := New(t, Options{})
			require.NotNil(t, h.App.Sessions())
			require.NotNil(t, h.Jobs)
			_, err := h.App.Cache().Get(t.Context(), "same")
			require.ErrorIs(t, err, cache.ErrNotFound)
			require.NoError(t, h.App.Cache().Set(t.Context(), "same", t.Name(), 0))
			s, err := h.App.Sessions().Create(t.Context())
			require.NoError(t, err)
			s.Put("same", t.Name())
			token, err := s.Save(t.Context())
			require.NoError(t, err)
			other := New(t, Options{})
			_, err = other.App.Sessions().Load(t.Context(), token)
			require.ErrorIs(t, err, session.ErrNotFound)
			require.NoError(t, h.Start(t.Context()))
			require.NoError(t, h.Close(t.Context()))
			require.NoError(t, h.Close(t.Context()))
		})
	}
}

// TestOverridesAndOptOuts catches defaults replacing explicit caller dependencies or being created after opt-out.
func TestOverridesAndOptOuts(t *testing.T) {
	h := New(t, Options{NoDefaultCache: true, NoDefaultQueue: true})
	require.Nil(t, h.App.Cache())
	require.Nil(t, h.App.Sessions())
	require.Nil(t, h.Jobs)
	c := memorycache.New()
	t.Cleanup(func() { require.NoError(t, c.Shutdown(context.Background())) })
	q := memoryqueue.New()
	sessions, err := session.New(session.Options{Store: session.CacheStore{Cache: c}})
	require.NoError(t, err)
	cfg := NewConfig(map[string]string{"CUSTOM": "set"})
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	h = New(t, Options{NoDefaultCache: true, NoDefaultQueue: true, App: app.Options{Cache: c, Queue: q, Config: cfg, Sessions: sessions, Database: db, DatabaseDialect: database.SQLite}})
	require.Same(t, c, h.App.Cache())
	require.Same(t, cfg, h.App.Config())
	require.Same(t, sessions, h.App.Sessions())
	require.Nil(t, h.Jobs)
	require.NoError(t, h.Start(t.Context()))
	require.NoError(t, h.Close(t.Context()))
	require.NoError(t, db.PingContext(t.Context()))
	require.NoError(t, c.Set(t.Context(), "still", "owned", 0))
	require.NoError(t, q.Push(t.Context()))
	h = New(t, Options{NoDefaultCache: true, App: app.Options{Sessions: sessions}})
	require.Same(t, sessions, h.App.Sessions())
}

// TestLifecycleFailures catches wrong setup/boot ordering and failure to clean partial startup.
func TestLifecycleFailures(t *testing.T) {
	cause := errors.New("startup failure")
	for _, phase := range []string{"success", "register", "boot", "cancel"} {
		t.Run(phase, func(t *testing.T) {
			h := New(t, Options{})
			p := &lifecyclePlugin{phase: phase, cause: cause}
			require.NoError(t, h.App.UsePlugin(p))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p.cancel = cancel
			err := h.Start(ctx)
			if phase == "success" {
				require.NoError(t, err)
				require.Equal(t, []string{"register", "boot"}, p.events)
			} else {
				if phase == "cancel" {
					require.ErrorIs(t, err, context.Canceled)
				} else {
					require.ErrorIs(t, err, cause)
				}
				require.ErrorIs(t, h.Start(t.Context()), app.ErrStartupFailed)
			}
			require.NoError(t, h.Close(context.Background()))
			require.Equal(t, "shutdown", p.events[len(p.events)-1])
			require.Equal(t, 1, p.shutdowns)
		})
	}
}

// TestStartupBudgetAndTestCancellation catches unbounded startup or loss of test cancellation.
func TestStartupBudgetAndTestCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &testTB{TB: t, ctx: t.Context()}
		h := New(fake, Options{StartupTimeout: time.Second})
		require.NoError(t, h.App.UsePlugin(&lifecyclePlugin{phase: "wait"}))
		require.ErrorIs(t, h.Start(t.Context()), context.DeadlineExceeded)
		fake.runCleanup()
	})
	ctx, cancel := context.WithCancel(t.Context())
	fake := &testTB{TB: t, ctx: ctx}
	h := New(fake, Options{})
	cancel()
	require.ErrorIs(t, h.Start(context.Background()), context.Canceled)
	fake.runCleanup()
	require.Empty(t, fake.failures)
}

// TestCloseAttemptsBothAndRetriesAfterCancellation catches skipped cache cleanup and canceled automatic cleanup.
func TestCloseAttemptsBothAndRetriesAfterCancellation(t *testing.T) {
	fake := &testTB{TB: t, ctx: t.Context()}
	h := New(fake, Options{})
	p := &lifecyclePlugin{phase: "success", shutdownErr: errors.New("plugin shutdown")}
	require.NoError(t, h.App.UsePlugin(p))
	require.NoError(t, h.Start(t.Context()))
	original := h.ownedCache
	cacheErr := errors.New("cache shutdown")
	owned := &shutdownCache{err: cacheErr}
	h.ownedCache = owned
	err := h.Close(t.Context())
	require.ErrorIs(t, err, p.shutdownErr)
	require.ErrorIs(t, err, cacheErr)
	require.Equal(t, 1, owned.calls)
	require.NoError(t, original.Shutdown(t.Context()))
	fake.runCleanup()
	require.Len(t, fake.failures, 1)
	fake = &testTB{TB: t, ctx: t.Context()}
	h = New(fake, Options{})
	p = &lifecyclePlugin{phase: "success"}
	require.NoError(t, h.App.UsePlugin(p))
	require.NoError(t, h.Start(t.Context()))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, h.Close(ctx), context.Canceled)
	fake.runCleanup()
	require.Empty(t, fake.failures)
	require.Equal(t, 1, p.shutdowns)
}

// TestConstructorFailureRegistersCleanup catches leaks when app.New rejects configuration.
func TestConstructorFailureRegistersCleanup(t *testing.T) {
	fake := &testTB{TB: t, ctx: t.Context()}
	func() {
		defer func() { require.Equal(t, "fatal", recover()) }()
		New(fake, Options{App: app.Options{Config: NewConfig(map[string]string{"SESSION_LIFETIME": "bad"})}})
	}()
	require.Len(t, fake.cleanups, 1)
	fake.runCleanup()
	require.Empty(t, fake.failures)
}

// lifecyclePlugin exposes ordering, cooperative cancellation, and cleanup to the harness tests.
type lifecyclePlugin struct {
	// phase selects the lifecycle failure to exercise.
	phase string
	// cause is the injected startup error.
	cause error
	// shutdownErr is the injected cleanup error.
	shutdownErr error
	// cancel ends the caller's startup context.
	cancel context.CancelFunc
	// events retains synchronous callback order.
	events []string
	// shutdowns counts cleanup invocations.
	shutdowns int
}

// Name identifies this test plugin.
func (*lifecyclePlugin) Name() string { return "lifecycle" }

// Version supplies a valid plugin version.
func (*lifecyclePlugin) Version() string { return "v0.0.1" }

// Dependencies declares no dependencies.
func (*lifecyclePlugin) Dependencies() []plugin.DependencyDesc { return nil }

// Register tracks setup and optionally fails or waits for cancellation.
func (p *lifecyclePlugin) Register(ctx context.Context, _ *plugin.App) (*plugin.Registration, error) {
	p.events = append(p.events, "register")
	if p.phase == "wait" {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if p.phase == "cancel" {
		p.cancel()
		return nil, ctx.Err()
	}
	if p.phase == "register" {
		return nil, p.cause
	}
	return &plugin.Registration{}, nil
}

// Boot tracks boot after registration.
func (p *lifecyclePlugin) Boot(context.Context, *plugin.App) error {
	p.events = append(p.events, "boot")
	if p.phase == "boot" {
		return p.cause
	}
	return nil
}

// Shutdown verifies cleanup context health and records ownership.
func (p *lifecyclePlugin) Shutdown(ctx context.Context, _ *plugin.App) error {
	p.events = append(p.events, "shutdown")
	p.shutdowns++
	if p.phase == "shutdown wait" {
		<-ctx.Done()
		return ctx.Err()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("no cleanup deadline")
	}
	return p.shutdownErr
}

// shutdownCache injects a cleanup failure independently of application shutdown.
type shutdownCache struct {
	// calls counts shutdown attempts.
	calls int
	// err supplies the cleanup outcome.
	err error
}

// Shutdown records each cleanup attempt.
func (c *shutdownCache) Shutdown(context.Context) error { c.calls++; return c.err }

// testTB captures fatal construction and deferred cleanup behavior.
type testTB struct {
	// TB supplies the rest of the test interface.
	testing.TB
	// ctx is the simulated test lifetime.
	ctx context.Context
	// cleanups retains callbacks until explicitly invoked.
	cleanups []func()
	// failures retains automatic cleanup errors.
	failures []string
}

// Context supplies an independently cancellable test lifetime.
func (t *testTB) Context() context.Context { return t.ctx }

// Cleanup retains callbacks for deterministic execution.
func (t *testTB) Cleanup(f func()) { t.cleanups = append(t.cleanups, f) }

// Fatalf stops construction at its failure site.
func (t *testTB) Fatalf(string, ...any) { panic("fatal") }

// Errorf captures automatic cleanup errors.
func (t *testTB) Errorf(s string, _ ...any) { t.failures = append(t.failures, s) }

// runCleanup runs callbacks in testing's reverse registration order.
func (t *testTB) runCleanup() {
	for i := len(t.cleanups) - 1; i >= 0; i-- {
		t.cleanups[i]()
	}
	t.cleanups = nil
}

// TestCleanupBudget catches cleanup hooks running without the configured deadline.
func TestCleanupBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &testTB{TB: t, ctx: t.Context()}
		h := New(fake, Options{CleanupTimeout: time.Second})
		p := &lifecyclePlugin{phase: "shutdown wait"}
		require.NoError(t, h.App.UsePlugin(p))
		require.NoError(t, h.Start(t.Context()))
		require.ErrorIs(t, h.Close(t.Context()), context.DeadlineExceeded)
		fake.runCleanup()
		require.Len(t, fake.failures, 1)
	})
}

// TestInjectedSchedulerRemainsCallerOwned catches helper startup or shutdown of an injected scheduler.
func TestInjectedSchedulerRemainsCallerOwned(t *testing.T) {
	sc, err := scheduler.New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sc.Shutdown()) })
	h := New(t, Options{App: app.Options{Scheduler: sc}})
	require.NoError(t, h.Start(t.Context()))
	require.NoError(t, h.Close(t.Context()))
	_, err = sc.Schedule("0 * * * *", func(context.Context) error { t.Error("scheduler started implicitly"); return nil }, scheduler.JobConfig{Namespace: "owner", Name: "after close"})
	require.NoError(t, err)
}
