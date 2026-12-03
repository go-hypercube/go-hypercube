package web

import (
	"context"
	"net/http"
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
	for _, scope := range []string{"route", "group"} {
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
								route := r.Get("/commit", func(c *Context) error {
									session, err := c.Session()
									require.NoError(t, err)
									require.Equal(t, "retained", session.Get("value"))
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
								if scope == "route" {
									route.Middleware(derive)
								}
							})
							r.Get("/read", func(c *Context) error {
								session, err := c.Session()
								require.NoError(t, err)
								return c.Text(http.StatusOK, session.Get("value").(string))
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
									require.Equal(t, "retained", session.Get("value"))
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
