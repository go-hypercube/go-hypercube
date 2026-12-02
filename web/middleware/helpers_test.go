package middleware_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/web"
	memoryqueue "github.com/go-hypercube/hypercube-queue-memory"
	"github.com/stretchr/testify/require"
)

// testConfig supplies an empty application configuration.
type testConfig struct{}

// Lookup reports all optional settings absent.
func (testConfig) Lookup(string) (string, bool) { return "", false }

// ReadString returns the empty default.
func (testConfig) ReadString(string) string { return "" }

// ReadInt returns the zero default.
func (testConfig) ReadInt(string) (int64, error) { return 0, nil }

// ReadFloat returns the zero default.
func (testConfig) ReadFloat(string) (float64, error) { return 0, nil }

// newSite creates an isolated application with caller-owned mock dependencies.
func newSite(t *testing.T, logger *slog.Logger, options ...web.Option) *web.Server {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	mock.ExpectClose()
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	a, err := app.New(&app.Options{Config: testConfig{}, Logger: logger, Database: db, DatabaseDialect: database.SQLite, Cache: &sessionCache{values: make(map[string]string)}, Queue: memoryqueue.New()})
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, a.Shutdown(ctx))
	})
	defaults := []web.Option{web.WithDevelopment(true), web.WithCSRFKey([]byte(strings.Repeat("k", 32)))}
	return web.New(a, append(defaults, options...)...)
}

// prepare builds the public handler without starting a listener.
func prepare(t *testing.T, site *web.Server) http.Handler {
	t.Helper()
	h, err := site.Handler(t.Context())
	require.NoError(t, err)
	return h
}

// request performs an in-memory request against an initialized handler.
func request(h http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	for key, value := range headers {
		r.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// ok writes a small successful response.
func ok(c *web.Context) error { return c.Text(http.StatusOK, "ok") }

// sessionCache provides only the cache operations used by browser sessions, with
// no background janitor so virtual-time tests own every goroutine.
type sessionCache struct {
	// Cache embeds the unused cache contract operations; session tests never call them.
	cache.Cache
	// mu serializes access across requests.
	mu sync.Mutex
	// values stores session payloads for the lifetime of one test.
	values map[string]string
}

// Get returns a session payload or the portable cache miss sentinel.
func (c *sessionCache) Get(ctx context.Context, key string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.values[key]
	if !ok {
		return "", cache.ErrNotFound
	}
	return value, nil
}

// Set stores a payload; expiration is not exercised by these session fixtures.
func (c *sessionCache) Set(ctx context.Context, key, value string, _ time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values[key] = value
	return nil
}

// Delete removes a stored session payload.
func (c *sessionCache) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.values, key)
	return nil
}
