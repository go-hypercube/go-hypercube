package middleware_test

import (
	"context"
	"errors"
	"testing"
	"time"

	rl "github.com/go-hypercube/go-hypercube/ratelimiter"
	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/middleware"
	"github.com/stretchr/testify/require"
)

func TestRateLimit(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		allowed, failed, open bool
		retry                 time.Duration
		status                int
		header                string
	}{
		{"allowed", true, false, false, 0, 200, ""}, {"denied", false, false, false, 1500 * time.Millisecond, 429, "2"}, {"unknown", false, false, false, -1, 429, ""}, {"error", false, true, false, 0, 500, ""}, {"fail open", false, true, true, 0, 200, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSite(t, nil)
			observed := false
			m, e := middleware.RateLimit(middleware.RateLimitOptions{
				Limiter: rl.Func(func(ctx context.Context, key string, cost int64) (rl.Result, error) {
					require.Equal(t, "user", key)
					require.Equal(t, int64(2), cost)
					if tc.failed {
						return rl.Result{}, errors.New("storage failed")
					}
					return rl.Result{Allowed: tc.allowed, RetryAfter: tc.retry}, nil
				}),
				Key: func(*web.Context) (string, error) { return "user", nil }, Cost: func(*web.Context) (int64, error) { return 2, nil }, FailOpen: tc.open, OnError: func(*web.Context, error) { observed = true },
			})
			require.NoError(t, e)
			s.API("/api", func(r *web.Router) {
				r.Get("/limited", func(c *web.Context) error { return c.Text(200, "ok") }).Middleware(m)
			})
			w := request(prepare(t, s), "GET", "/api/limited", "", nil)
			require.Equal(t, tc.status, w.Code)
			require.Equal(t, tc.header, w.Header().Get("Retry-After"))
			require.Equal(t, tc.failed, observed)
		})
	}
}

func TestRateLimitInvalidOptions(t *testing.T) {
	_, e := middleware.RateLimit(middleware.RateLimitOptions{})
	require.ErrorIs(t, e, middleware.ErrInvalidOptions)
}

// TestRateLimitCallbackErrors verifies extraction failures never reach admission.
func TestRateLimitCallbackErrors(t *testing.T) {
	for _, stage := range []string{"key", "cost", "invalid cost"} {
		t.Run(stage, func(t *testing.T) {
			s := newSite(t, nil)
			m, e := middleware.RateLimit(middleware.RateLimitOptions{
				Limiter: rl.Func(func(context.Context, string, int64) (rl.Result, error) {
					t.Fatal("admission called after invalid extraction")
					return rl.Result{}, nil
				}),
				Key: func(*web.Context) (string, error) {
					if stage == "key" {
						return "", errors.New("key failed")
					}
					return "key", nil
				},
				Cost: func(*web.Context) (int64, error) {
					if stage == "cost" {
						return 0, errors.New("cost failed")
					}
					return 0, nil
				},
			})
			require.NoError(t, e)
			s.API("/api", func(r *web.Router) {
				r.Get("/limited", func(c *web.Context) error { t.Fatal("downstream called"); return nil }).Middleware(m)
			})
			w := request(prepare(t, s), "GET", "/api/limited", "", nil)
			require.Equal(t, 500, w.Code)
		})
	}
}
