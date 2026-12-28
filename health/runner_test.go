package health

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// TestRunnerAggregation checks precedence, order, and safe classifications.
func TestRunnerAggregation(t *testing.T) {
	for _, optional := range []bool{false, true} {
		r, err := New(Options{Checks: []Check{{Name: "db", Optional: optional, Run: func(context.Context) error { return errors.New("SECRET") }}, {Name: "panic", Optional: true, Run: func(context.Context) error { panic("SECRET") }}}})
		require.NoError(t, err)
		report := r.Check(t.Context())
		want := Unavailable
		if optional {
			want = Degraded
		}
		require.Equal(t, want, report.Status)
		require.Equal(t, "error", report.Checks[0].Code)
		require.Equal(t, "panic", report.Checks[1].Code)
		require.NotContains(t, fmt.Sprint(report), "SECRET")
	}
	r, err := New(Options{})
	require.NoError(t, err)
	require.Equal(t, Healthy, r.Check(t.Context()).Status)
}

// TestInvalidOptions checks invalid registrations and budgets.
func TestInvalidOptions(t *testing.T) {
	ok := Check{Name: "ok", Run: func(context.Context) error { return nil }}
	for _, o := range []Options{{Timeout: -1}, {Checks: []Check{{Name: "x"}}}, {Checks: []Check{{Name: " ", Run: ok.Run}}}, {Checks: []Check{ok, ok}}, {Checks: []Check{{Name: "x", Timeout: -1, Run: ok.Run}}}} {
		_, err := New(o)
		require.ErrorIs(t, err, ErrInvalidOptions)
	}
}

// TestOptionsAreCopied checks immutable registrations and canceled child contexts.
func TestOptionsAreCopied(t *testing.T) {
	var child <-chan struct{}
	checks := []Check{{Name: "ok", Run: func(ctx context.Context) error { child = ctx.Done(); return nil }}}
	r, err := New(Options{Checks: checks})
	require.NoError(t, err)
	checks[0].Name = "changed"
	require.Equal(t, "ok", r.Check(t.Context()).Checks[0].Name)
	select {
	case <-child:
	default:
		t.Fatal("child context not canceled")
	}
}

// TestRunnerDeadlines checks total, per-check, override and caller deadlines.
func TestRunnerDeadlines(t *testing.T) {
	for _, budget := range []time.Duration{0, 100 * time.Millisecond, 3 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			checks := make([]Check, 6)
			for i := range checks {
				checks[i] = Check{Name: fmt.Sprint(i), Run: func(ctx context.Context) error { <-ctx.Done(); return nil }}
			}
			checks[0].Timeout = budget
			r, err := New(Options{Checks: checks})
			require.NoError(t, err)
			start := time.Now()
			report := r.Check(t.Context())
			require.Equal(t, 2*time.Second, time.Since(start))
			require.Equal(t, Unavailable, report.Status)
			require.Equal(t, "timeout", report.Reason)
			if budget == 3*time.Second {
				require.Equal(t, "skipped", report.Checks[1].Code)
			} else {
				want := 500 * time.Millisecond
				if budget != 0 {
					want = budget
				}
				require.Equal(t, want, report.Checks[0].Duration)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
			defer cancel()
			require.Equal(t, "timeout", r.Check(ctx).Reason)
		})
	}
}

// TestRunnerCancellationSkipsRemaining checks cancellation even after a nil return.
func TestRunnerCancellationSkipsRemaining(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, err := New(Options{Checks: []Check{{Name: "first", Run: func(context.Context) error { cancel(); return nil }}, {Name: "second", Run: func(context.Context) error { t.Fatal("called"); return nil }}}})
	require.NoError(t, err)
	report := r.Check(ctx)
	require.Equal(t, Unavailable, report.Status)
	require.Equal(t, "canceled", report.Reason)
	require.Equal(t, "skipped", report.Checks[1].Code)
}

// TestRunnerConcurrentReports checks independent reports across calls.
func TestRunnerConcurrentReports(t *testing.T) {
	r, err := New(Options{Checks: []Check{{Name: "ok", Run: func(context.Context) error { return nil }}}})
	require.NoError(t, err)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { report := r.Check(t.Context()); report.Checks[0].Name = "mutated" })
	}
	wg.Wait()
	require.Equal(t, "ok", r.Check(t.Context()).Checks[0].Name)
}
