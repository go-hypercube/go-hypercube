package web

import (
	"testing"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/storage"
	"github.com/stretchr/testify/require"
)

// TestRequestSharesStorageManager catches request-local manager replacement.
func TestRequestSharesStorageManager(t *testing.T) {
	manager, err := storage.NewManager(nil)
	require.NoError(t, err)
	a := testApp(t, nil, func(o *app.Options) { o.Storage = manager })
	s := New(a)
	s.API("/api", func(r *Router) {
		r.Get("/files", func(c *Context) error {
			require.Same(t, manager, c.Storage())
			_, err := c.Storage().Disk(storage.NewDiskKey("missing"))
			require.ErrorIs(t, err, storage.ErrDiskNotFound)
			return c.NoContent()
		})
	})
	require.Equal(t, 204, request(prepare(t, s), "GET", "/api/files", "", "", nil).Code)
}
