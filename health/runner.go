package health

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Runner owns immutable registrations and starts no goroutines.
type Runner struct {
	// timeout bounds each invocation cooperatively.
	timeout time.Duration
	// checks holds detached registrations.
	checks []Check
}

// New validates and copies registrations. Negative budgets are invalid.
func New(options Options) (*Runner, error) {
	if options.Timeout < 0 {
		return nil, fmt.Errorf("%w: negative overall timeout", ErrInvalidOptions)
	}
	if options.Timeout == 0 {
		options.Timeout = 2 * time.Second
	}
	r := &Runner{timeout: options.Timeout, checks: append([]Check(nil), options.Checks...)}
	names := make(map[string]bool)
	for i := range r.checks {
		c := &r.checks[i]
		if strings.TrimSpace(c.Name) == "" || names[c.Name] || c.Run == nil || c.Timeout < 0 {
			return nil, fmt.Errorf("%w: invalid or duplicate check at index %d", ErrInvalidOptions, i)
		}
		names[c.Name] = true
		if c.Timeout == 0 {
			c.Timeout = 500 * time.Millisecond
		}
	}
	return r, nil
}

// Check executes callbacks synchronously. Callers own cancellation and joining
// their calls before dependencies are released. Callbacks must honor ctx.
func (r *Runner) Check(ctx context.Context) Report {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	report := Report{Status: Healthy, Checks: make([]Result, 0, len(r.checks))}
	for _, c := range r.checks {
		result := Result{Name: c.Name, Status: Healthy, Code: "skipped"}
		if ctx.Err() == nil {
			start := time.Now()
			child, stop := context.WithTimeout(ctx, c.Timeout)
			result.Code = run(child, c.Run)
			stop()
			result.Duration = time.Since(start)
		}
		if result.Code != "ok" {
			result.Status = Unavailable
			if c.Optional {
				result.Status = Degraded
			}
			if result.Status == Unavailable || report.Status == Healthy {
				report.Status = result.Status
			}
		}
		report.Checks = append(report.Checks, result)
	}
	if err := ctx.Err(); err != nil {
		report.Status = Unavailable
		report.Reason = contextCode(ctx)
	}
	return report
}

// run contains collaborator panics without inspecting or formatting their values.
func run(ctx context.Context, fn func(context.Context) error) (code string) {
	code = "panic"
	defer func() {
		if recover() != nil {
			code = "panic"
		}
	}()
	err := fn(ctx)
	if ctx.Err() != nil {
		return contextCode(ctx)
	}
	if err != nil {
		return "error"
	}
	return "ok"
}

// contextCode maps a canceled context to a fixed, safe outcome.
func contextCode(ctx context.Context) string {
	if ctx.Err() == context.DeadlineExceeded {
		return "timeout"
	}
	return "canceled"
}
