package middleware_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/middleware"
	"github.com/stretchr/testify/require"
)

// TestCooperativeTimeout verifies fake-time deadlines without a background handler goroutine.
func TestCooperativeTimeout(t *testing.T) {
	for _, scope := range []string{"before-routing", "route"} {
		for _, result := range []string{"nil", "deadline", "wrapped-deadline", "validation"} {
			for _, written := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/written=%t", scope, result, written), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						s := newSite(t, nil)
						timeout, err := middleware.Timeout(time.Hour)
						require.NoError(t, err)
						if scope == "before-routing" {
							s.BeforeRouting(timeout)
						}
						s.API("/api", func(r *web.Router) {
							route := r.Get("/slow", func(c *web.Context) error {
								if written {
									if err := c.Text(200, "prefix"); err != nil {
										return err
									}
								}
								<-c.Request.Context().Done()
								switch result {
								case "deadline":
									return c.Request.Context().Err()
								case "wrapped-deadline":
									return fmt.Errorf("database operation: %w", c.Request.Context().Err())
								case "validation":
									return &web.ValidationError{Fields: map[string][]web.Violation{"name": {{Code: "required"}}}}
								}
								return nil
							})
							if scope == "route" {
								route.Middleware(timeout)
							}
						})
						started := time.Now()
						w := request(prepare(t, s), "GET", "/api/slow", "", nil)
						require.Equal(t, time.Hour, time.Since(started))
						if written {
							require.Equal(t, 200, w.Code)
							require.Equal(t, "prefix", w.Body.String())
						} else {
							require.Equal(t, 504, w.Code)
							require.JSONEq(t, `{"message":"request timed out"}`, w.Body.String())
						}
					})
				})
			}
		}
	}
}

// TestThrottleBoundedBacklogAndCancellation uses channels to prove queue admission and release.
func TestThrottleBoundedBacklogAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSite(t, nil)
		limit, err := middleware.Throttle(middleware.ThrottleOptions{Limit: 1, BacklogLimit: 1, BacklogTimeout: time.Hour, RetryAfter: 1500 * time.Millisecond})
		require.NoError(t, err)
		s.BeforeRouting(limit)
		entered, release := make(chan struct{}), make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		defer unblock()
		var calls atomic.Int32
		s.API("/api", func(r *web.Router) {
			r.Get("/{action}", func(c *web.Context) error {
				calls.Add(1)
				if c.Param("action") == "hold" {
					close(entered)
					<-release
				}
				return c.Text(200, c.Param("action"))
			})
		})
		h := prepare(t, s)
		firstDone := make(chan struct{})
		go func() { defer close(firstDone); request(h, "GET", "/api/hold", "", nil) }()
		<-entered
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		queued := httptest.NewRequest(http.MethodGet, "/api/canceled", nil).WithContext(ctx)
		queuedDone := make(chan struct{})
		go func() { defer close(queuedDone); h.ServeHTTP(httptest.NewRecorder(), queued) }()
		synctest.Wait()
		w := request(h, "GET", "/api/overflow", "", nil)
		require.Equal(t, 503, w.Code)
		require.Equal(t, "2", w.Header().Get("Retry-After"))
		cancel()
		<-queuedDone
		require.Equal(t, int32(1), calls.Load())
		secondDone := make(chan struct{})
		second := httptest.NewRecorder()
		go func() {
			defer close(secondDone)
			h.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/api/queued", nil))
		}()
		synctest.Wait()
		unblock()
		<-firstDone
		<-secondDone
		require.Equal(t, 200, second.Code)
		require.Equal(t, "queued", second.Body.String())
		require.Equal(t, int32(2), calls.Load())
	})
}

// TestThrottleBacklogTimeoutAndPanicCleanup covers queue expiry and failed handler lifetimes.
func TestThrottleBacklogTimeoutAndPanicCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSite(t, nil)
		limit, err := middleware.Throttle(middleware.ThrottleOptions{Limit: 1, BacklogLimit: 1, BacklogTimeout: time.Hour})
		require.NoError(t, err)
		s.BeforeRouting(limit)
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		defer unblock()
		s.API("/api", func(r *web.Router) {
			r.Get("/hold", func(c *web.Context) error { close(entered); <-release; return c.NoContent() })
			r.Get("/panic", func(*web.Context) error { panic("release capacity") })
			r.Get("/ok", ok)
		})
		h := prepare(t, s)
		done := make(chan struct{})
		go func() { defer close(done); request(h, "GET", "/api/hold", "", nil) }()
		<-entered
		started := time.Now()
		w := request(h, "GET", "/api/ok", "", nil)
		require.Equal(t, 503, w.Code)
		require.Equal(t, time.Hour, time.Since(started))
		unblock()
		<-done
		require.Equal(t, 500, request(h, "GET", "/api/panic", "", nil).Code)
		require.Equal(t, 200, request(h, "GET", "/api/ok", "", nil).Code)
	})
}

// TestThrottleRetainsNativeCallbacks holds capacity after an asynchronous response completes.
func TestThrottleRetainsNativeCallbacks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSite(t, nil)
		limit, err := middleware.Throttle(middleware.ThrottleOptions{Limit: 1})
		require.NoError(t, err)
		s.BeforeRouting(limit)
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		defer unblock()
		s.API("/api", func(r *web.Router) {
			r.Get("/slow", func(c *web.Context) error { close(entered); <-c.Request.Context().Done(); <-release; return nil }).Middleware(
				web.FromMiddleware(func(next http.Handler) http.Handler { return http.TimeoutHandler(next, time.Hour, "timeout") }),
			)
			r.Get("/ok", ok)
		})
		h := prepare(t, s)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/slow", nil).WithContext(ctx))
		}()
		<-entered
		cancel()
		<-done
		require.Equal(t, 503, w.Code)
		require.Equal(t, 503, request(h, "GET", "/api/ok", "", nil).Code)
		unblock()
		synctest.Wait()
		require.Equal(t, 200, request(h, "GET", "/api/ok", "", nil).Code)
	})
}
