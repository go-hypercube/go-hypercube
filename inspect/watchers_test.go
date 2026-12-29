package inspect

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/event"
	memory "github.com/go-hypercube/hypercube-cache-memory"
	"github.com/mattn/go-sqlite3"
)

// roundTripFunc supplies an explicit outbound transport for ownership checks.
type roundTripFunc func(*http.Request) (*http.Response, error)

// RoundTrip implements http.RoundTripper.
func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// closeBody tracks whether observation consumes or closes a response early.
type closeBody struct {
	io.Reader
	closed bool
}

// Close records resource release by the caller.
func (b *closeBody) Close() error { b.closed = true; return nil }

// TestWatchersCorrelateAndPreserveResults verifies real cache, SQL, logs and HTTP under one root.
func TestWatchersCorrelateAndPreserveResults(t *testing.T) {
	i, err := New(Options{Redactor: redactTest})
	if err != nil {
		t.Fatal(err)
	}
	ctx := event.StartActivity(t.Context())
	root := event.ActivityFrom(ctx).ID
	c := i.Cache(memory.New())
	if err := c.Set(ctx, "key", "secret", time.Minute); err != nil {
		t.Fatal(err)
	}
	value, err := c.Get(ctx, "key")
	if err != nil || value != "secret" {
		t.Fatal(value, err)
	}
	if _, err := c.Get(ctx, "absent"); err != cache.ErrNotFound {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(i.Handler(slog.NewTextHandler(&logs, nil)))
	logger.InfoContext(ctx, "secret log", slog.Group("credentials", "password", "secret"), "safe", "secret")
	body := &closeBody{Reader: strings.NewReader(`{"value":"secret"}`)}
	calls := 0
	tr := i.Transport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Context().Err() != nil {
			t.Fatal("lost context")
		}
		return &http.Response{StatusCode: http.StatusCreated, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: body}, nil
	}))
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://user:secret@example.com/path?token=secret", nil)
	resp, err := tr.RoundTrip(req)
	if err != nil || calls != 1 || body.closed {
		t.Fatal("transport ownership", err)
	}
	content, err := io.ReadAll(resp.Body)
	if err != nil || string(content) != `{"value":"secret"}` {
		t.Fatal(string(content), err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	var drv driver.Driver = &sqlite3.SQLiteDriver{}
	db := sql.OpenDB(i.Connector(&sqliteConnector{driver: drv}))
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := db.ExecContext(ctx, "CREATE TABLE example (value TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO example VALUES (?)", "secret"); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.QueryRowContext(ctx, "SELECT value FROM example").Scan(&got); err != nil || got != "secret" {
		t.Fatal(got, err)
	}
	if err := i.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	p, err := i.Store().List(t.Context(), Query{Related: root, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	cats := map[string]bool{}
	for _, e := range p.Entries {
		cats[e.Category] = true
		if strings.Contains(e.Title+e.Error+strings.Join(mapValues(e.Data), " "), "secret") {
			t.Fatalf("secret retained %+v", e)
		}
		if _, ok := e.Data["value"]; ok {
			t.Fatal("cache preview enabled by default")
		}
	}
	for _, cat := range []string{"queries", "cache", "logs", "http"} {
		if !cats[cat] {
			t.Fatal("missing", cat, p)
		}
	}
	if !strings.Contains(logs.String(), "secret log") {
		t.Fatal("underlying logger changed")
	}
}

// sqliteConnector opens a fresh in-memory SQLite connection for the decorated driver.
type sqliteConnector struct{ driver driver.Driver }

// Connect preserves caller cancellation before opening SQLite.
func (c *sqliteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.driver.Open(":memory:")
}

// Driver exposes the underlying driver for database/sql.
func (c *sqliteConnector) Driver() driver.Driver { return c.driver }

// mapValues gathers captured scalar values for secrecy assertions.
func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// TestDeepLogGroupsRemainBounded verifies hostile nesting cannot grow retained capture indefinitely.
func TestDeepLogGroupsRemainBounded(t *testing.T) {
	i, err := New(Options{Redactor: redactTest})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	logger := slog.New(i.Handler(slog.NewTextHandler(&output, nil)))
	attr := slog.String("leaf", "value")
	for range 64 {
		attr = slog.Attr{Key: "nested", Value: slog.GroupValue(attr)}
	}
	logger.LogAttrs(t.Context(), slog.LevelInfo, "deep groups", attr)
	if err := i.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	page, err := i.Store().List(t.Context(), Query{Category: "logs"})
	if err != nil || len(page.Entries) != 1 || !page.Entries[0].Truncated {
		t.Fatalf("unbounded group capture %+v %v", page, err)
	}
	if !strings.Contains(output.String(), "leaf=value") {
		t.Fatal("underlying log changed")
	}
}
