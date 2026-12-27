package web

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/session"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	"github.com/stretchr/testify/require"
)

// TestStatelessHTTPWithoutProviders verifies API routes allocate no sessions or cookies.
func TestStatelessHTTPWithoutProviders(t *testing.T) {
	a, err := app.New(&app.Options{Config: testConfig{}, Logger: slog.Default()})
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		require.NoError(t, a.Shutdown(ctx))
	})
	s := New(a)
	s.API("/api", func(r *Router) { r.Get("/ping", func(c *Context) error { return c.Text(200, "ok") }) })
	response := request(prepare(t, s), "GET", "/api/ping", "", "", nil)
	require.Equal(t, 200, response.Code)
	require.Equal(t, "ok", response.Body.String())
	require.Empty(t, response.Result().Cookies())
	require.Nil(t, a.Cache())
	require.Nil(t, a.Sessions())
	require.Nil(t, a.DB())
}

// TestBrowserProviderSelection validates absence, invalid injection and independent overrides.
func TestBrowserProviderSelection(t *testing.T) {
	for _, mode := range []string{"absent", "invalid", "web", "application", "override"} {
		t.Run(mode, func(t *testing.T) {
			provider, err := session.New(session.Options{Store: session.CacheStore{Cache: memorycache.New()}})
			require.NoError(t, err)
			o := &app.Options{Config: testConfig{}, Logger: slog.Default()}
			if mode == "application" || mode == "override" {
				o.Sessions = provider
			}
			a, err := app.New(o)
			require.NoError(t, err)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				require.NoError(t, a.Shutdown(ctx))
			})
			options := []Option{WithCSRFKey([]byte(strings.Repeat("k", 32))), WithDevelopment(true)}
			if mode == "web" || mode == "override" {
				webProvider, err := session.New(session.Options{Store: session.CacheStore{Cache: memorycache.New()}})
				require.NoError(t, err)
				options = append(options, WithSessionProvider(webProvider))
			}
			if mode == "invalid" {
				options = append(options, WithSessionProvider(&session.Provider{}))
			}
			s := New(a, options...)
			s.Web(func(r *Router) { r.Get("/", func(c *Context) error { return c.Text(200, "ok") }) })
			_, err = s.Handler(t.Context())
			switch mode {
			case "absent":
				require.ErrorIs(t, err, session.ErrProviderRequired)
				require.ErrorIs(t, a.RegisterJob(), app.ErrShutdown)
			case "invalid":
				require.ErrorIs(t, err, session.ErrInvalidOptions)
				require.ErrorIs(t, a.RegisterJob(), app.ErrShutdown)
			default:
				require.NoError(t, err)
				if mode == "override" {
					require.NotSame(t, a.Sessions(), s.sessions)
				}
			}
			require.Nil(t, a.Cache())
			if mode == "web" {
				require.Nil(t, a.Sessions())
			}
		})
	}
}

// TestBearerSessionsValidatesAtSetup rejects missing and zero-value providers.
func TestBearerSessionsValidatesAtSetup(t *testing.T) {
	m, err := BearerSessions(nil)
	require.Nil(t, m)
	require.ErrorIs(t, err, session.ErrProviderRequired)
	m, err = BearerSessions(&session.Provider{})
	require.Nil(t, m)
	require.ErrorIs(t, err, session.ErrInvalidOptions)
}
