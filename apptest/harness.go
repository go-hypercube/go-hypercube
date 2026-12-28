// Package apptest provides isolated applications with test-owned defaults and cleanup.
package apptest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/job/jobtest"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
)

// defaultTimeout bounds cooperative startup and normal cleanup.
const defaultTimeout = 5 * time.Second

// Options selects application dependencies and the helper-owned defaults.
type Options struct {
	// App supplies explicit dependencies. Non-nil values take precedence over defaults.
	App app.Options
	// NoDefaultCache suppresses only the helper-created cache and its derived session provider.
	NoDefaultCache bool
	// NoDefaultQueue suppresses only the helper-created recording queue.
	NoDefaultQueue bool
	// StartupTimeout bounds Start and defaults to five seconds; negative values are invalid.
	StartupTimeout time.Duration
	// CleanupTimeout bounds Close and automatic cleanup and defaults to five seconds.
	// Negative values are invalid. Framework startup-failure cleanup keeps its own budget.
	CleanupTimeout time.Duration
}

// Harness owns an unstarted application and only dependencies created by New.
// Register plugins, jobs, services, and routes before Start or webtest.Prepare.
// Workers and schedulers run only when explicitly started by the test; the test
// must stop them before closing the harness. A Harness must not be copied.
type Harness struct {
	// App is the application under test, initially unstarted.
	App *app.App
	// Jobs is the default recorder, or nil when the queue is supplied or disabled.
	Jobs *jobtest.Recorder
	// testContext supplies cancellation from the owning test to startup.
	testContext context.Context
	// startupTimeout limits cooperative lifecycle work.
	startupTimeout time.Duration
	// cleanupTimeout limits each normal cleanup attempt.
	cleanupTimeout time.Duration
	// ownedCache is the helper-created cache; injected resources remain caller-owned.
	ownedCache interface {
		// Shutdown stops the expiration janitor, even when the context is canceled.
		Shutdown(context.Context) error
	}
}

// New constructs an unstarted app with isolated configuration, a discard logger,
// fresh memory cache/session storage, and a fresh recording queue. Explicit App
// dependencies win, including when the corresponding default is disabled.
// Cleanup is registered before construction can fail and uses a fresh context.
func New(tb testing.TB, opts Options) *Harness {
	tb.Helper()
	h := &Harness{testContext: tb.Context(), startupTimeout: opts.StartupTimeout, cleanupTimeout: opts.CleanupTimeout}
	if h.startupTimeout == 0 {
		h.startupTimeout = defaultTimeout
	}
	if h.cleanupTimeout == 0 {
		h.cleanupTimeout = defaultTimeout
	}
	tb.Cleanup(func() {
		if err := h.Close(context.Background()); err != nil {
			tb.Errorf("close test application: %v", err)
		}
	})
	if h.startupTimeout < 0 || h.cleanupTimeout < 0 {
		tb.Fatalf("application test timeouts must be positive")
		return nil
	}
	dependencies := opts.App
	if dependencies.Config == nil {
		dependencies.Config = NewConfig(nil)
	}
	if dependencies.Logger == nil {
		dependencies.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if dependencies.Cache == nil && !opts.NoDefaultCache {
		c := memorycache.New()
		h.ownedCache = c
		dependencies.Cache = c
	}
	if dependencies.Queue == nil && !opts.NoDefaultQueue {
		h.Jobs = jobtest.NewRecorder()
		dependencies.Queue = h.Jobs
	}
	var err error
	h.App, err = app.New(&dependencies)
	if err != nil {
		tb.Fatalf("construct test application: %v", err)
		return nil
	}
	return h
}

// Start performs Setup then Boot synchronously, honoring ctx, test cancellation,
// and StartupTimeout. Hooks must cooperate with cancellation. HTTP tests can use
// webtest.Prepare instead; it calls the existing Server.Handler lifecycle.
func (h *Harness) Start(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, h.startupTimeout)
	defer cancel()
	stop := context.AfterFunc(h.testContext, cancel)
	defer stop()
	if h.testContext.Err() != nil {
		cancel()
	}
	if err := h.App.Setup(ctx); err != nil {
		return fmt.Errorf("setup test application: %w", err)
	}
	if err := h.App.Boot(ctx); err != nil {
		return fmt.Errorf("boot test application: %w", err)
	}
	return nil
}

// Close shuts down the application before its owned cache and joins both errors.
// It honors ctx and CleanupTimeout, attempts cache shutdown even after an app
// error or panic, and can be repeated. Automatic cleanup retries with a fresh
// context if an earlier canceled call could not shut down the app. Injected
// databases, caches, queues, and schedulers are never closed by the harness.
func (h *Harness) Close(ctx context.Context) (err error) {
	ctx, cancel := context.WithTimeout(ctx, h.cleanupTimeout)
	defer cancel()
	defer func() {
		if h.ownedCache != nil {
			if cacheErr := h.ownedCache.Shutdown(ctx); cacheErr != nil {
				err = errors.Join(err, fmt.Errorf("shutdown test cache: %w", cacheErr))
			}
		}
	}()
	if h.App != nil {
		if appErr := h.App.Shutdown(ctx); appErr != nil {
			err = fmt.Errorf("shutdown test application: %w", appErr)
		}
	}
	return err
}
