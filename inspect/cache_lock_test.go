package inspect

import (
	"context"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/cache"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	"github.com/stretchr/testify/require"
)

// TestCacheWatcherLockDelegation proves embedded locks preserve backend identity.
func TestCacheWatcherLockDelegation(t *testing.T) {
	c := memorycache.New()
	defer func() { require.NoError(t, c.Shutdown(context.Background())) }()
	i := &Inspector{}
	watched := i.Cache(c)
	l, err := watched.Lock(t.Context(), "key", time.Minute)
	require.NoError(t, err)
	h, err := c.Lock(t.Context(), "key", time.Minute)
	require.Nil(t, h)
	require.ErrorIs(t, err, cache.ErrLockHeld)
	require.NoError(t, l.Release(t.Context()))
	h, err = c.Lock(t.Context(), "key", time.Minute)
	require.NoError(t, err)
	require.NoError(t, h.Release(t.Context()))
}
