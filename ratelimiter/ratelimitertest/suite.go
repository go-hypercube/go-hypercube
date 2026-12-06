// Package ratelimitertest provides a reusable admission contract suite.
package ratelimitertest

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	rl "github.com/go-hypercube/go-hypercube/ratelimiter"
)

// Factory creates two independent handles sharing a fresh budget. Use a unique
// namespace per invocation. The factory owns cleanup through t.Cleanup.
type Factory func(*testing.T, rl.Policy) (rl.Limiter, rl.Limiter)

// Run verifies weighted, concurrent, isolated and canceled admission. The long
// period prevents meaningful refill during the test; fixed-window tests should
// not be scheduled across UTC midnight.
func Run(t *testing.T, f Factory) {
	t.Helper()
	for _, a := range []rl.Algorithm{rl.FixedWindow, rl.SlidingWindow, rl.SlidingWindowCounter, rl.TokenBucket, rl.GCRA} {
		t.Run(string(a), func(t *testing.T) {
			l, other := f(t, rl.Policy{Algorithm: a, Limit: 10, Period: 24 * time.Hour})
			ctx, cancelRequest := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancelRequest()
			r, e := l.Allow(ctx, "weighted", 7)
			if e != nil || !r.Allowed || r.Remaining != 3 {
				t.Fatal(r, e)
			}
			r, e = other.Allow(ctx, "weighted", 4)
			if e != nil || r.Allowed || r.Remaining != 3 || r.RetryAfter <= 0 {
				t.Fatal(r, e)
			}
			r, e = other.Allow(ctx, "weighted", 3)
			if e != nil || !r.Allowed {
				t.Fatal(r, e)
			}
			r, e = l.Allow(ctx, "other", 11)
			if e != nil || r.Allowed || r.RetryAfter != -1 {
				t.Fatal(r, e)
			}
			r, e = l.Allow(ctx, "other", 10)
			if e != nil || !r.Allowed {
				t.Fatal(r, e)
			}
			if _, e = l.Allow(ctx, "invalid", 0); !errors.Is(e, rl.ErrInvalidCost) {
				t.Fatal(e)
			}
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			if _, e = l.Allow(canceled, "cancel", 1); !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
			var wg sync.WaitGroup
			var accepted atomic.Int64
			for i := 0; i < 30; i++ {
				limiter := l
				if i%2 != 0 {
					limiter = other
				}
				wg.Go(func() {
					r, e := limiter.Allow(ctx, "concurrent", 1)
					if e != nil {
						t.Error(e)
					}
					if r.Allowed {
						accepted.Add(1)
					}
				})
			}
			wg.Wait()
			if accepted.Load() != 10 {
				t.Fatal(accepted.Load())
			}
		})
	}
}
