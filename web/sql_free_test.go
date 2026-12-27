package web

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/app"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	memoryqueue "github.com/go-hypercube/hypercube-queue-memory"
	"github.com/stretchr/testify/require"
)

// TestSQLFreeHTTP exercises stateless and browser routes with no SQL allocation.
func TestSQLFreeHTTP(t *testing.T) {
	a, err := app.New(&app.Options{Config: testConfig{}, Cache: memorycache.New(), Queue: memoryqueue.New(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, a.Shutdown(ctx))
	})
	s := New(a, WithCSRFKey([]byte(strings.Repeat("k", 32))), WithDevelopment(true))
	s.API("/api", func(r *Router) {
		r.Get("/ping", func(c *Context) error { return c.JSON(200, map[string]string{"message": "ok"}) })
	})
	s.Web(func(r *Router) {
		r.Get("/session", func(c *Context) error {
			session, err := c.Session()
			if err != nil {
				return err
			}
			if c.Query("set") == "true" {
				session.Put("name", "alice")
			}
			name, _ := session.Get("name")
			return c.Text(200, name)
		})
	})
	h := prepare(t, s)
	response := request(h, "GET", "/api/ping", "", "", nil)
	require.Equal(t, 200, response.Code)
	require.JSONEq(t, `{"message":"ok"}`, response.Body.String())
	first := request(h, "GET", "/session?set=true", "", "", nil)
	require.Equal(t, 200, first.Code)
	second := request(h, "GET", "/session", "", "", first.Result().Cookies())
	require.Equal(t, 200, second.Code)
	require.Equal(t, "alice", second.Body.String())
}
