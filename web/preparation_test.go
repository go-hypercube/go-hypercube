package web

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAfterRoutes verifies frozen snapshots, callback ordering and single preparation.
func TestAfterRoutes(t *testing.T) {
	s := testSite(t)
	route := s.Get("/prepared", ok).Name("prepared")
	calls := 0
	s.AfterRoutes(func(ctx context.Context, routes []*Route) error {
		require.NoError(t, ctx.Err())
		require.Len(t, routes, 1)
		require.Same(t, route, routes[0])
		require.Equal(t, "prepared", route.Info().Name)
		require.PanicsWithValue(t, ErrFrozen, func() { route.Name("late") })
		routes[0] = nil
		calls++
		return nil
	})
	s.AfterRoutes(func(_ context.Context, routes []*Route) error {
		require.Equal(t, 1, calls)
		require.Same(t, route, routes[0])
		calls++
		return nil
	})
	prepare(t, s)
	require.Equal(t, 2, calls)
	_, err := s.Handler(t.Context())
	require.ErrorIs(t, err, ErrStarted)
	require.PanicsWithValue(t, ErrFrozen, func() { s.AfterRoutes(nil) })
}

// TestAfterRoutesFailure verifies preparation failures preserve their cause.
func TestAfterRoutesFailure(t *testing.T) {
	for _, nilHook := range []bool{false, true} {
		s := testSite(t)
		cause := errors.New("contract invalid")
		if nilHook {
			s.AfterRoutes(nil)
		} else {
			s.AfterRoutes(func(context.Context, []*Route) error { return cause })
		}
		_, err := s.Handler(t.Context())
		if nilHook {
			require.Error(t, err)
		} else {
			require.ErrorIs(t, err, cause)
		}
	}
}

// TestStatelessDoesNotClaimFallback verifies isolated JSON routes preserve browser errors.
func TestStatelessDoesNotClaimFallback(t *testing.T) {
	s := testSite(t)
	s.Stateless(func(r *Router) { r.Get("/document", ok) })
	h := prepare(t, s)
	w := request(h, "GET", "/missing", "", "", nil)
	require.Contains(t, w.Header().Get("Content-Type"), "text/html")
	require.True(t, s.Routes()[0].API)
}
