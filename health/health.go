// Package health provides explicit, cooperative dependency readiness checks.
package health

import (
	"context"
	"errors"
	"time"
)

// ErrInvalidOptions identifies invalid health configuration.
var ErrInvalidOptions = errors.New("invalid health options")

// Status describes availability.
type Status string

const (
	// Healthy means all checks passed.
	Healthy Status = "healthy"
	// Degraded means only optional checks failed.
	Degraded Status = "degraded"
	// Unavailable means a required check or the overall budget failed.
	Unavailable Status = "unavailable"
)

// Check registers a concurrency-safe callback that must honor its context.
type Check struct {
	// Name is a nonsecret diagnostic label, unique within a runner.
	Name string
	// Optional keeps a failure from removing the instance from service.
	Optional bool
	// Timeout overrides the default 500ms budget; zero selects the default.
	Timeout time.Duration
	// Run performs a non-mutating probe, honoring cancellation.
	Run func(context.Context) error
}

// Options configures immutable checks.
type Options struct {
	// Timeout caps an entire invocation; zero selects two seconds.
	Timeout time.Duration
	// Checks run serially in this order and are copied during construction.
	Checks []Check
}

// Result contains safe diagnostic information, never raw collaborator errors.
type Result struct {
	// Name identifies the registered check.
	Name string
	// Status indicates the check's contribution to readiness.
	Status Status
	// Duration measures callback execution.
	Duration time.Duration
	// Code is ok, error, timeout, canceled, panic, or skipped.
	Code string
}

// Report is an independent snapshot of readiness or lifecycle health.
type Report struct {
	// Status aggregates the selected checks or application lifecycle.
	Status Status
	// Reason is a fixed lifecycle or context failure code.
	Reason string
	// Checks contains safe results in registration order.
	Checks []Result
}
