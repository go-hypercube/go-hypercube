package middleware

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/go-hypercube/go-hypercube/i18n"

	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/internal/requeststate"
)

// ThrottleOptions configures a shared in-flight request budget, not a rate limit.
type ThrottleOptions struct {
	// Limit is the positive maximum number of active request lifetimes.
	Limit int
	// BacklogLimit is the maximum waiting count; zero rejects immediately when full.
	BacklogLimit int
	// BacklogTimeout must be positive when BacklogLimit is nonzero.
	BacklogTimeout time.Duration
	// RetryAfter optionally supplies Retry-After on capacity/queue-timeout responses.
	RetryAfter time.Duration
}

// throttler owns semaphore state shared by every chain using its middleware instance.
type throttler struct {
	// active contains one token per admitted request lifetime.
	active chan struct{}
	// waiting bounds requests awaiting an active token.
	waiting chan struct{}
	// timeout bounds a request's residence in the waiting backlog.
	timeout time.Duration
}

// Throttle bounds active requests and an optional waiting backlog. Excess or
// expired backlog capacity returns 503, while canceled waiters return their context
// error without starting next. Slots remain held through admitted native callbacks.
// Reusing the returned middleware shares a budget across routes. Invalid options
// wrap ErrInvalidOptions; all timers and tokens have synchronous owners.
func Throttle(options ThrottleOptions) (web.Middleware, error) {
	if options.Limit < 1 || options.BacklogLimit < 0 || options.RetryAfter < 0 ||
		options.BacklogTimeout < 0 || (options.BacklogLimit > 0 && options.BacklogTimeout <= 0) {
		return nil, fmt.Errorf("%w: throttle requires a positive limit, nonnegative backlog/retry, and a bounded backlog timeout", ErrInvalidOptions)
	}
	t := &throttler{
		active:  make(chan struct{}, options.Limit),
		waiting: make(chan struct{}, options.BacklogLimit),
		timeout: options.BacklogTimeout,
	}
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			admitted, err := t.acquire(c.Request.Context())
			if err != nil {
				return err
			}
			if !admitted {
				if options.RetryAfter > 0 {
					seconds := options.RetryAfter / time.Second
					if options.RetryAfter%time.Second != 0 {
						seconds++
					}
					c.Response.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
				}
				return web.AbortLocalized(http.StatusServiceUnavailable, i18n.Message{ID: "web.capacity_exceeded"})
			}
			release := func() { <-t.active }
			if state := requeststate.FromContext(c.Request.Context()); state != nil {
				state.OnDone(release)
			} else {
				defer release()
			}
			return next(c)
		}
	}, nil
}

// acquire admits a live request immediately or waits within both backlog limits.
// A false result with nil error represents exhausted capacity or backlog timeout.
func (t *throttler) acquire(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	select {
	case t.active <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-t.active
			return false, err
		}
		return true, nil
	default:
	}
	select {
	case t.waiting <- struct{}{}:
		defer func() { <-t.waiting }()
	default:
		return false, nil
	}
	timer := time.NewTimer(t.timeout)
	defer timer.Stop()
	select {
	case t.active <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-t.active
			return false, err
		}
		return true, nil
	case <-ctx.Done():
		return false, ctx.Err()
	case <-timer.C:
		return false, nil
	}
}
