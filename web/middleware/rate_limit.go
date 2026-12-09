package middleware

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/go-hypercube/go-hypercube/i18n"

	rl "github.com/go-hypercube/go-hypercube/ratelimiter"
	"github.com/go-hypercube/go-hypercube/web"
)

// RateLimitOptions configures identity, weight and storage-failure handling.
type RateLimitOptions struct {
	// Limiter supplies atomic admission decisions.
	Limiter rl.Limiter
	// Key is required; applications explicitly choose trusted identity sources.
	Key func(*web.Context) (string, error)
	// Cost defaults to one when nil.
	Cost func(*web.Context) (int64, error)
	// FailOpen continues downstream on limiter errors when explicitly enabled.
	FailOpen bool
	// OnError observes limiter errors; required when FailOpen is true.
	OnError func(*web.Context, error)
}

// RateLimit returns middleware that rejects exhausted budgets with HTTP 429.
func RateLimit(o RateLimitOptions) (web.Middleware, error) {
	if o.Limiter == nil || o.Key == nil || (o.FailOpen && o.OnError == nil) {
		return nil, fmt.Errorf("%w: rate limiter, key and fail-open observer required", ErrInvalidOptions)
	}
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			key, err := o.Key(c)
			if err != nil {
				return err
			}
			cost := int64(1)
			if o.Cost != nil {
				cost, err = o.Cost(c)
				if err != nil {
					return err
				}
			}
			if cost <= 0 {
				return rl.ErrInvalidCost
			}
			result, err := o.Limiter.Allow(c.Request.Context(), key, cost)
			if err != nil {
				if o.OnError != nil {
					o.OnError(c, err)
				}
				if o.FailOpen && c.Request.Context().Err() == nil {
					return next(c)
				}
				return err
			}
			if result.Allowed {
				return next(c)
			}
			if result.RetryAfter > 0 {
				seconds := result.RetryAfter / time.Second
				if result.RetryAfter%time.Second != 0 {
					seconds++
				}
				c.Response.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
			}
			return web.AbortLocalized(http.StatusTooManyRequests, i18n.Message{ID: "web.rate_limit_exceeded"})
		}
	}, nil
}
