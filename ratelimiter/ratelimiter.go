// Package ratelimiter defines portable, immediate, weighted rate admission.
package ratelimiter

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"
)

// Limiter atomically admits all of cost or none of it. Implementations must be
// concurrency safe. Errors invalidate Result; a transport error may leave the
// consumption outcome unknown, so callers must not blindly retry.
type Limiter interface {
	// Allow attempts immediate admission. Cost must be positive.
	Allow(context.Context, string, int64) (Result, error)
}

// Result describes a decision. Rejection is not an error.
type Result struct {
	// Allowed reports whether the entire cost was consumed.
	Allowed bool
	// Limit is window allowance or burst capacity; -1 means unknown.
	Limit int64
	// Remaining is available whole cost units; -1 means unknown.
	Remaining int64
	// RetryAfter estimates time until the same cost fits without competition.
	// Zero means admitted; -1 means unknown or impossible.
	RetryAfter time.Duration
}

// Func adapts a concurrency-safe user callback to Limiter.
type Func func(context.Context, string, int64) (Result, error)

// Allow forwards to the callback, whose author owns contract compliance.
func (f Func) Allow(ctx context.Context, key string, cost int64) (Result, error) {
	return f(ctx, key, cost)
}

// Algorithm selects an admission policy.
type Algorithm string

const (
	// FixedWindow uses epoch-aligned windows.
	FixedWindow Algorithm = "fixed_window"
	// SlidingWindow records exact accepted events in the rolling period.
	SlidingWindow Algorithm = "sliding_window"
	// SlidingWindowCounter weights the previous fixed window approximately.
	SlidingWindowCounter Algorithm = "sliding_window_counter"
	// TokenBucket refills continuously from an initially full bucket.
	TokenBucket Algorithm = "token_bucket"
	// GCRA uses virtual scheduling with burst tolerance.
	GCRA Algorithm = "gcra"
)

var (
	// ErrInvalidCost identifies nonpositive request costs.
	ErrInvalidCost = errors.New("ratelimiter: cost must be positive")
	// ErrInvalidPolicy identifies invalid or unsupported policy values.
	ErrInvalidPolicy = errors.New("ratelimiter: invalid policy")
)

// Policy is immutable for the lifetime of a limiter. Period resolution is one
// microsecond. Limits and burst are capped at one billion for portable arithmetic.
type Policy struct {
	// Algorithm must be explicitly selected.
	Algorithm Algorithm
	// Limit is allowance per Period (refill rate for bucket algorithms).
	Limit int64
	// Period must be a positive whole number of microseconds, at most 24 hours.
	Period time.Duration
	// Burst is bucket capacity; zero defaults to Limit. Windows require zero.
	Burst int64
}

// Normalize validates policy and supplies its burst default.
func (p Policy) Normalize() (Policy, error) {
	if p.Limit < 1 || p.Limit > 1e9 || p.Period < time.Microsecond || p.Period > 24*time.Hour || p.Period%time.Microsecond != 0 {
		return p, ErrInvalidPolicy
	}
	switch p.Algorithm {
	case TokenBucket, GCRA:
		if p.Burst == 0 {
			p.Burst = p.Limit
		}
		if p.Burst < 1 || p.Burst > 1e9 || float64(p.Burst)*float64(p.Period/time.Microsecond)/float64(p.Limit) > float64((24*time.Hour)/time.Microsecond) {
			return p, ErrInvalidPolicy
		}
	case FixedWindow, SlidingWindow, SlidingWindowCounter:
		if p.Burst != 0 {
			return p, ErrInvalidPolicy
		}
	default:
		return p, ErrInvalidPolicy
	}
	return p, nil
}

// Capacity returns the largest admissible cost for a normalized policy.
func (p Policy) Capacity() int64 {
	if p.Burst > 0 {
		return p.Burst
	}
	return p.Limit
}

// Scope fingerprints namespace and normalized policy, isolating policy changes.
func (p Policy) Scope(namespace string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q/%s/%d/%d/%d", namespace, p.Algorithm, p.Limit, p.Period, p.Burst))))
}

// Key hashes an arbitrary key to a portable storage identifier.
func Key(key string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(key))) }
