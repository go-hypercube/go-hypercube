package requeststate_test

import (
	"context"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-hypercube/go-hypercube/web/internal/requeststate"
	"github.com/stretchr/testify/require"
)

// TestSharedStateAndCompletion verifies derived requests retain metadata and cleanup runs once.
func TestSharedStateAndCompletion(t *testing.T) {
	ctx, state, created := requeststate.Ensure(t.Context(), "[::ffff:192.0.2.1]:8080")
	require.True(t, created)
	require.Equal(t, netip.MustParseAddr("192.0.2.1"), state.IP())
	derived, cancel := context.WithCancel(ctx)
	defer cancel()
	_, same, created := requeststate.Ensure(derived, "203.0.113.1:80")
	require.False(t, created)
	require.Same(t, state, same)
	state.SetID("id")
	state.SetIP(netip.MustParseAddr("2001:db8::1234"))
	require.Equal(t, "id", same.ID())
	require.Equal(t, "2001:db8::1234", same.IP().String())
	var order []int
	state.OnDone(func() { order = append(order, 1) })
	state.OnDone(func() { order = append(order, 2) })
	state.Complete()
	state.Complete()
	state.OnDone(func() { order = append(order, 3) })
	require.Equal(t, []int{2, 1, 3}, order)
}

// TestConcurrentCompletionRegistration verifies racing completion never loses or repeats callbacks.
func TestConcurrentCompletionRegistration(t *testing.T) {
	_, state, _ := requeststate.Ensure(context.Background(), "192.0.2.1:80")
	var called atomic.Int32
	var group sync.WaitGroup
	for range 32 {
		group.Go(func() { state.OnDone(func() { called.Add(1) }) })
		group.Go(state.Complete)
	}
	group.Wait()
	state.Complete()
	require.Equal(t, int32(32), called.Load())
}
