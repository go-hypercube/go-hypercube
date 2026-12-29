package inspect

import (
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/web"
	memory "github.com/go-hypercube/hypercube-cache-memory"
	"github.com/mattn/go-sqlite3"
)

// TestConcurrentRequestTimelines verifies real outer requests own distinct nested activity.
func TestConcurrentRequestTimelines(t *testing.T) {
	i, err := New(Options{Redactor: redactTest})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(i.Handler(slog.NewTextHandler(io.Discard, nil)))
	a, err := app.New(&app.Options{Logger: logger, Cache: i.Cache(memory.New())})
	if err != nil {
		t.Fatal(err)
	}
	if err := i.Attach(a); err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(i.Connector(&sqliteConnector{driver: &sqlite3.SQLiteDriver{}}))
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	transport := i.Transport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	}))
	s := web.New(a)
	s.API("/work", func(r *web.Router) {
		r.Get("/{id}", func(c *web.Context) error {
			ctx := c.Request.Context()
			var n int
			if err := db.QueryRowContext(ctx, "SELECT 1").Scan(&n); err != nil {
				return err
			}
			_, _ = a.Cache().Get(ctx, c.Param("id"))
			logger.InfoContext(ctx, "request work", "id", c.Param("id"))
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/work", nil)
			response, err := transport.RoundTrip(req)
			if err != nil {
				return err
			}
			if err := response.Body.Close(); err != nil {
				return err
			}
			return c.NoContent()
		})
	})
	h, err := s.Handler(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/work/key", nil))
			if w.Code != http.StatusNoContent {
				t.Errorf("changed business response %d %s", w.Code, w.Body.String())
			}
		})
	}
	wg.Wait()
	if err := a.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := i.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	requests, err := i.Store().List(t.Context(), Query{Category: "requests", Limit: 200})
	if err != nil || len(requests.Entries) != 12 {
		t.Fatalf("%+v %v", requests, err)
	}
	roots := map[string]bool{}
	for _, request := range requests.Entries {
		if request.Incomplete || roots[request.RootID] {
			t.Fatalf("mixed request roots %+v", request)
		}
		roots[request.RootID] = true
		related, err := i.Store().List(t.Context(), Query{Related: request.RootID, Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		categories := map[string]bool{}
		for _, entry := range related.Entries {
			categories[entry.Category] = true
		}
		for _, category := range []string{"requests", "queries", "cache", "logs", "http"} {
			if !categories[category] {
				t.Fatalf("missing %s from request timeline %+v", category, related)
			}
		}
	}
}
