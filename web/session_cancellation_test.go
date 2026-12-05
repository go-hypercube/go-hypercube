package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/stretchr/testify/require"
)

// sessionCancellationCache stores sessions without background workers and lets
// tests observe the context passed to blocking persistence operations.
type sessionCancellationCache struct {
	// Cache supplies unused cache operations; session tests only get, set, and delete.
	cache.Cache
	// values retains the sessions created during the test.
	values map[string]string
	// onDelete models a store operation that honors cancellation.
	onDelete func(context.Context) error
	// onSet optionally blocks a commit until its context is canceled.
	onSet func(context.Context) error
}

// Get returns a stored session or the portable cache-miss sentinel.
func (c *sessionCancellationCache) Get(_ context.Context, key string) (string, error) {
	value, ok := c.values[key]
	if !ok {
		return "", cache.ErrNotFound
	}
	return value, nil
}

// Set runs the optional cancellation-aware operation before retaining a session.
func (c *sessionCancellationCache) Set(ctx context.Context, key, value string, _ time.Duration) error {
	if c.onSet != nil {
		if err := c.onSet(ctx); err != nil {
			return err
		}
	}
	c.values[key] = value
	return nil
}

// Delete runs the cancellation-aware operation before removing a session.
func (c *sessionCancellationCache) Delete(ctx context.Context, key string) error {
	if err := c.onDelete(ctx); err != nil {
		return err
	}
	delete(c.values, key)
	return nil
}

// sessionOperationKey identifies current handler metadata in the store context.
type sessionOperationKey struct{}

// TestSessionCommitsHonorHandlerContext checks that response writes use the live
// handler deadline and values while retaining the previously loaded SCS state.
func TestSessionCommitsHonorHandlerContext(t *testing.T) {
	for _, scope := range []string{"route", "group", "native-route", "native-group", "native-global", "native-nested", "native-buffered"} {
		for _, response := range []string{"body", "header", "flush"} {
			for _, outcome := range []string{"deadline", "canceled", "success"} {
				t.Run(scope+"/"+response+"/"+outcome, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						store := &sessionCancellationCache{values: make(map[string]string)}
						s := New(testApp(t, store), WithDevelopment(true), WithCSRFKey([]byte("01234567890123456789012345678901")))
						derive := func(next Handler) Handler {
							return func(c *Context) error {
								ctx := context.WithValue(c.Request.Context(), sessionOperationKey{}, "handler")
								ctx, cancel := context.WithTimeout(ctx, time.Second)
								defer cancel()
								if outcome == "canceled" {
									cancel()
								}
								c.Request = c.Request.WithContext(ctx)
								return next(c)
							}
						}
						if strings.HasPrefix(scope, "native-") {
							derive = FromMiddleware(func(next http.Handler) http.Handler {
								return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
									if r.URL.Path != "/scoped/commit" {
										next.ServeHTTP(w, r)
										return
									}
									ctx := context.WithValue(r.Context(), sessionOperationKey{}, "handler")
									ctx, cancel := context.WithTimeout(ctx, time.Second)
									defer cancel()
									if outcome == "canceled" {
										cancel()
									}
									if scope == "native-buffered" {
										rec := httptest.NewRecorder()
										next.ServeHTTP(rec, r.WithContext(ctx))
										for key, values := range rec.Header() {
											w.Header()[key] = values
										}
										w.WriteHeader(rec.Code)
										// Persistence failures intentionally reject the buffered body.
										_, _ = w.Write(rec.Body.Bytes())
										return
									}
									next.ServeHTTP(struct{ http.ResponseWriter }{w}, r.WithContext(ctx))
								})
							})
						}
						if scope == "native-global" {
							s.Middleware(derive)
						}
						s.Web(func(r *Router) {
							r.Get("/seed", func(c *Context) error {
								session, err := c.Session()
								require.NoError(t, err)
								session.Put("value", "retained")
								return c.NoContent()
							})
							r.Group("/scoped", func(r *Router) {
								if scope == "group" || scope == "native-group" || scope == "native-nested" {
									r.Middleware(derive)
								}
								route := r.Get("/commit", func(c *Context) error {
									session, err := c.Session()
									require.NoError(t, err)
									require.Equal(t, "retained", sessionString(session, "value"))
									session.Put("value", "updated")
									switch response {
									case "header":
										return c.NoContent()
									case "flush":
										return http.NewResponseController(c.Response).Flush()
									default:
										return c.Text(http.StatusOK, "commit succeeded")
									}
								})
								if scope == "route" || scope == "native-route" || scope == "native-nested" || scope == "native-buffered" {
									route.Middleware(derive)
								}
							})
							r.Get("/read", func(c *Context) error {
								session, err := c.Session()
								require.NoError(t, err)
								return c.Text(http.StatusOK, sessionString(session, "value"))
							})
						})
						h := prepare(t, s)
						seed := request(h, "GET", "/seed", "", "", nil)
						require.Equal(t, http.StatusNoContent, seed.Code)
						commits := 0
						store.onSet = func(ctx context.Context) error {
							commits++
							require.Equal(t, "handler", ctx.Value(sessionOperationKey{}))
							deadline, ok := ctx.Deadline()
							require.True(t, ok)
							require.Equal(t, time.Second, time.Until(deadline))
							if outcome == "success" {
								return nil
							}
							<-ctx.Done()
							return ctx.Err()
						}
						started := time.Now()
						w := request(h, "GET", "/scoped/commit", "", "", seed.Result().Cookies())
						wantValue := "retained"
						switch outcome {
						case "deadline":
							require.Equal(t, time.Second, time.Since(started))
							require.Equal(t, http.StatusGatewayTimeout, w.Code)
							require.Equal(t, 1, commits)
						case "canceled":
							require.Zero(t, time.Since(started))
							require.Equal(t, http.StatusInternalServerError, w.Code)
							require.Zero(t, commits)
						case "success":
							wantValue = "updated"
							wantStatus := http.StatusOK
							if response == "header" {
								wantStatus = http.StatusNoContent
							}
							require.Equal(t, wantStatus, w.Code)
							require.Equal(t, 1, commits)
						}
						if outcome != "success" {
							require.NotContains(t, w.Body.String(), "commit succeeded")
							for _, cookie := range w.Result().Cookies() {
								require.NotEqual(t, s.config.SessionCookie, cookie.Name)
							}
						}
						store.onSet = nil
						require.Equal(t, wantValue, request(h, "GET", "/read", "", "", seed.Result().Cookies()).Body.String())
					})
				})
			}
		}
	}
}

// TestNativeMiddlewarePendingSessionCommit checks that nested adapters preserve
// handler request changes and leave implicit commits live without changing callers.
func TestNativeMiddlewarePendingSessionCommit(t *testing.T) {
	for _, response := range []string{"implicit", "body", "header", "flush"} {
		t.Run(response, func(t *testing.T) {
			store := &sessionCancellationCache{values: make(map[string]string)}
			store.onSet = func(ctx context.Context) error {
				require.NoError(t, ctx.Err())
				require.Equal(t, "handler", ctx.Value(sessionOperationKey{}))
				return nil
			}
			s := New(testApp(t, store), WithDevelopment(true), WithCSRFKey([]byte("01234567890123456789012345678901")))
			adapt := FromMiddleware(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					ctx := context.WithValue(r.Context(), sessionOperationKey{}, "native")
					next.ServeHTTP(struct{ http.ResponseWriter }{w}, r.WithContext(ctx))
				})
			})
			s.Middleware(func(next Handler) Handler {
				return func(c *Context) error {
					original := c.Request
					err := next(c)
					require.Same(t, original, c.Request)
					return err
				}
			}, adapt)
			s.Web(func(r *Router) {
				r.Get("/save", func(c *Context) error {
					c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), sessionOperationKey{}, "handler"))
					session, err := c.Session()
					require.NoError(t, err)
					session.Put("value", "saved")
					switch response {
					case "body":
						return c.Text(http.StatusOK, "saved")
					case "header":
						return c.NoContent()
					case "flush":
						return http.NewResponseController(c.Response).Flush()
					default:
						return nil
					}
				}).Middleware(adapt)
			})
			w := request(prepare(t, s), "GET", "/save", "", "", nil)
			wantStatus := http.StatusOK
			if response == "header" {
				wantStatus = http.StatusNoContent
			}
			require.Equal(t, wantStatus, w.Code)
			require.Len(t, store.values, 1)
			var saved bool
			for _, cookie := range w.Result().Cookies() {
				if cookie.Name == s.config.SessionCookie {
					saved = true
				}
			}
			require.True(t, saved)
		})
	}
}

// TestNativeSessionCallbackCancellation checks that an unfinished callback is
// canceled and cannot persist while its copied Context outlives native return.
func TestNativeSessionCallbackCancellation(t *testing.T) {
	store := &sessionCancellationCache{values: make(map[string]string)}
	s := New(testApp(t, store), WithDevelopment(true), WithCSRFKey([]byte("01234567890123456789012345678901")))
	entered, canceled, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	s.Web(func(r *Router) {
		r.Get("/save", func(c *Context) error {
			session, err := c.Session()
			require.NoError(t, err)
			session.Put("value", "must not persist")
			close(entered)
			<-c.Request.Context().Done()
			close(canceled)
			<-release
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), sessionOperationKey{}, "late"))
			return Abort(http.StatusBadRequest, "late failure")
		}).Middleware(func(next Handler) Handler {
			return func(c *Context) error {
				original := c.Request
				err := next(c)
				require.Same(t, original, c.Request)
				return err
			}
		}, FromMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				go func() {
					defer close(done)
					// The callback owns this buffer after the native handler returns.
					next.ServeHTTP(httptest.NewRecorder(), r)
				}()
				awaitSignal(t, entered)
			})
		}))
	})
	tracker := &requestTracker{done: make(chan struct{})}
	h := tracker.wrap(prepare(t, s))
	t.Cleanup(func() {
		close(release)
		awaitSignal(t, done)
		awaitSignal(t, tracker.stop())
	})
	w := request(h, "GET", "/save", "", "", nil)
	awaitSignal(t, canceled)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.Empty(t, store.values)
}

// TestSessionOperationsHonorHandlerContext checks route and group cancellation,
// live deadlines, current context values, and preservation of loaded SCS state.
func TestSessionOperationsHonorHandlerContext(t *testing.T) {
	for _, scope := range []string{"route", "group"} {
		for _, operation := range []string{"renew", "invalidate"} {
			for _, canceled := range []bool{false, true} {
				t.Run(scope+"/"+operation+map[bool]string{false: "/deadline", true: "/canceled"}[canceled], func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						store := &sessionCancellationCache{values: make(map[string]string)}
						deleted := false
						store.onDelete = func(ctx context.Context) error {
							deleted = true
							require.Equal(t, "handler", ctx.Value(sessionOperationKey{}))
							deadline, ok := ctx.Deadline()
							require.True(t, ok)
							require.Equal(t, time.Second, time.Until(deadline))
							<-ctx.Done()
							return ctx.Err()
						}
						s := New(testApp(t, store), WithDevelopment(true), WithCSRFKey([]byte("01234567890123456789012345678901")))
						derive := func(next Handler) Handler {
							return func(c *Context) error {
								ctx := context.WithValue(c.Request.Context(), sessionOperationKey{}, "handler")
								ctx, cancel := context.WithTimeout(ctx, time.Second)
								defer cancel()
								if canceled {
									cancel()
								}
								c.Request = c.Request.WithContext(ctx)
								return next(c)
							}
						}
						s.Web(func(r *Router) {
							r.Get("/seed", func(c *Context) error {
								session, err := c.Session()
								require.NoError(t, err)
								session.Put("value", "retained")
								return c.NoContent()
							})
							r.Group("/scoped", func(r *Router) {
								if scope == "group" {
									r.Middleware(derive)
								}
								route := r.Get("/operation", func(c *Context) error {
									session, err := c.Session()
									require.NoError(t, err)
									require.Equal(t, "retained", sessionString(session, "value"))
									if operation == "renew" {
										err = session.Renew(c.Request.Context())
									} else {
										err = session.Invalidate(c.Request.Context())
									}
									want := context.DeadlineExceeded
									if canceled {
										want = context.Canceled
									}
									require.ErrorIs(t, err, want)
									return c.NoContent()
								})
								if scope == "route" {
									route.Middleware(derive)
								}
							})
						})
						h := prepare(t, s)
						seed := request(h, "GET", "/seed", "", "", nil)
						require.Equal(t, http.StatusNoContent, seed.Code)
						started := time.Now()
						w := request(h, "GET", "/scoped/operation", "", "", seed.Result().Cookies())
						require.Equal(t, http.StatusNoContent, w.Code)
						require.Equal(t, !canceled, deleted)
						if !canceled {
							require.Equal(t, time.Second, time.Since(started))
						}
						require.Len(t, store.values, 1, "failed operations must not delete the original session")
					})
				})
			}
		}
	}
}
