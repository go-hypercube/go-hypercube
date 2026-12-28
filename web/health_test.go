package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/health"
	"github.com/stretchr/testify/require"
)

// TestHealthPublicRoutes verifies status mapping, secrecy, and stateless HEAD.
func TestHealthPublicRoutes(t *testing.T) {
	for _, optional := range []bool{false, true} {
		a := healthApp(t, func(o *app.Options) {
			o.Database = nil
			o.DatabaseDialect = ""
			o.Cache = nil
			o.Queue = nil
			o.Health.Checks = []health.Check{{Name: "db", Optional: optional, Run: func(context.Context) error { return errors.New("SECRET") }}}
		})
		s := New(a).Health("/health", nil)
		h := prepare(t, s)
		for _, path := range []string{"/health/live", "/health/ready?details=true"} {
			w := request(h, "GET", path, "", "", nil)
			want := 200
			if path != "/health/live" && !optional {
				want = 503
			}
			require.Equal(t, want, w.Code)
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			require.NotContains(t, w.Body.String(), "SECRET")
			require.NotContains(t, w.Body.String(), "db")
			require.Empty(t, request(h, "HEAD", path, "", "", nil).Body.String())
		}
		require.Equal(t, 404, request(h, "GET", "/health/details", "", "", nil).Code)
		require.PanicsWithError(t, ErrFrozen.Error(), func() { s.Health("/other", nil) })
	}
}

// TestHealthDetailsAuthorization checks denial before callbacks and safe outcomes.
func TestHealthDetailsAuthorization(t *testing.T) {
	for _, method := range []string{"GET", "HEAD"} {
		for _, kind := range []string{"allow", "401", "403", "error", "panic"} {
			calls := 0
			var logs bytes.Buffer
			a := healthApp(t, func(o *app.Options) {
				o.Logger = slog.New(slog.NewTextHandler(&logs, nil))
				o.Health.Checks = []health.Check{{Name: "custom", Run: func(context.Context) error { calls++; return errors.New("SECRET") }}}
			})
			s := New(a).Health("/health", func(*Context) error {
				switch kind {
				case "401":
					return Abort(401, "SECRET")
				case "403":
					return Abort(403, "SECRET")
				case "error":
					return errors.New("SECRET")
				case "panic":
					panic("SECRET")
				}
				return nil
			})
			w := request(prepare(t, s), method, "/health/details", "", "", nil)
			want := 403
			switch kind {
			case "allow":
				want = 503
			case "401":
				want = 401
			case "panic":
				want = 500
			}
			require.Equal(t, want, w.Code)
			require.NotContains(t, w.Body.String(), "SECRET")
			require.NotContains(t, logs.String(), "SECRET")
			if kind == "allow" {
				require.Equal(t, 1, calls)
				if method == "GET" {
					require.Contains(t, w.Body.String(), "custom")
					require.Contains(t, w.Body.String(), "duration_ms")
				}
			} else {
				require.Zero(t, calls)
			}
		}
	}
}

// TestHealthAuthorizationDeadline verifies a late successful authorization is denied.
func TestHealthAuthorizationDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		a := healthApp(t, func(o *app.Options) {
			o.Health.Checks = []health.Check{{Name: "custom", Run: func(context.Context) error { calls++; return nil }}}
		})
		s := New(a).Health("/health", func(c *Context) error { <-c.Request.Context().Done(); return nil })
		w := request(prepare(t, s), "GET", "/health/details", "", "", nil)
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		require.Zero(t, calls)
	})
}

// TestHealthRoutesAreOptIn checks normal route freezing and conflicts.
func TestHealthRoutesAreOptIn(t *testing.T) {
	s := New(healthApp(t))
	s.API("/api", func(r *Router) { r.Get("/ok", ok) })
	require.Equal(t, 404, request(prepare(t, s), "GET", "/health/live", "", "", nil).Code)
	s = New(healthApp(t)).Health("/health", nil).Health("/health", nil)
	_, err := s.Handler(t.Context())
	require.ErrorIs(t, err, ErrInvalidRoute)
}

// healthListener signals when HTTP shutdown has closed admission.
type healthListener struct {
	// Listener is the underlying TCP listener.
	net.Listener
	// closed signals shutdown before request draining completes.
	closed chan struct{}
	// once guards repeated server close attempts.
	once sync.Once
}

// Close closes admission and notifies the test owner.
func (l *healthListener) Close() error {
	err := l.Listener.Close()
	l.once.Do(func() { close(l.closed) })
	return err
}

// TestHealthUnreadyBeforeHTTPDrain checks business and probe requests are joined.
func TestHealthUnreadyBeforeHTTPDrain(t *testing.T) {
	for _, probe := range []bool{false, true} {
		t.Run(map[bool]string{false: "business", true: "probe"}[probe], func(t *testing.T) {
			entered, release, cleaned := make(chan struct{}), make(chan struct{}), make(chan struct{})
			block := func(ctx context.Context) error {
				close(entered)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			a := healthApp(t, func(o *app.Options) {
				if probe {
					o.Health.Checks = []health.Check{{Name: "wait", Timeout: 5 * time.Second, Run: block}}
				}
			})
			var events []string
			p := &routesPlugin{name: "slow", events: &events, handler: func(c *Context) error {
				if !probe {
					if err := block(c.Request.Context()); err != nil {
						return err
					}
				}
				return ok(c)
			}, shutdown: func() { close(cleaned) }}
			require.NoError(t, a.UsePlugin(p))
			s := New(a).Health("/health", nil)
			h := prepare(t, s)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			l := &healthListener{Listener: listener, closed: make(chan struct{})}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.serve(ctx, l, h) }()
			response := make(chan error, 1)
			path := "/api/slow"
			if probe {
				path = "/health/ready"
			}
			go func() {
				client := http.Client{Timeout: 5 * time.Second}
				res, err := client.Get("http://" + l.Addr().String() + path)
				if err == nil {
					_, err = io.Copy(io.Discard, res.Body)
					_ = res.Body.Close()
				}
				response <- err
			}()
			<-entered
			cancel()
			<-l.closed
			require.Equal(t, "draining", a.Readiness(t.Context()).Reason)
			require.Equal(t, health.Healthy, a.Liveness().Status)
			select {
			case <-cleaned:
				t.Error("cleanup before drain")
			default:
			}
			close(release)
			require.NoError(t, <-response)
			require.NoError(t, <-done)
			<-cleaned
		})
	}
}

// healthApp constructs a provider-free application with owned test cleanup.
func healthApp(t *testing.T, configure ...func(*app.Options)) *app.App {
	t.Helper()
	options := &app.Options{Config: testConfig{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, fn := range configure {
		fn(options)
	}
	a, err := app.New(options)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Shutdown(context.Background())) })
	return a
}
