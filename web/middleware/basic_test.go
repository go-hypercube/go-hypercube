package middleware_test

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/middleware"
	"github.com/google/uuid"
	"github.com/rs/cors"
	"github.com/stretchr/testify/require"
)

// TestRequestIDAndLogging verifies IDs and full client addresses reach every log path.
func TestRequestIDAndLogging(t *testing.T) {
	var logs bytes.Buffer
	s := newSite(t, slog.New(slog.NewTextHandler(&logs, nil)))
	ip, err := middleware.RealIP(middleware.RealIPOptions{TrustedProxies: []string{"192.0.2.0/24"}})
	require.NoError(t, err)
	s.BeforeRouting(middleware.RequestID(), ip)
	s.API("/api", func(r *web.Router) {
		r.Get("/id", func(c *web.Context) error {
			c.Logger().Info("handler log")
			return c.Text(200, c.RequestID()+" "+c.ClientIP().String())
		})
		r.Get("/panic", func(*web.Context) error { panic("test panic") })
		r.Get("/error", func(*web.Context) error { return errors.New("test error") })
	})
	h := prepare(t, s)
	id := "48a762f1-144d-48f0-b681-175c26c98ac6"
	for _, path := range []string{"/api/id", "/api/panic", "/api/error", "/api/missing"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = "192.0.2.10:3210"
		r.Header.Set("X-Request-ID", id)
		r.Header.Set("X-Forwarded-For", "2001:db8::1234")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, id, w.Header().Get("X-Request-ID"))
		if path == "/api/id" {
			require.Equal(t, id+" 2001:db8::1234", w.Body.String())
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		require.Contains(t, line, "request_id="+id)
		require.Contains(t, line, "client_ip=2001:db8::1234")
	}
	for _, incoming := range []string{"", "invalid\tidentifier"} {
		w := request(h, "GET", "/api/id", "", map[string]string{"X-Request-ID": incoming})
		_, err := uuid.Parse(w.Header().Get("X-Request-ID"))
		require.NoError(t, err)
		require.Contains(t, w.Body.String(), w.Header().Get("X-Request-ID"))
	}
}

// TestBeforeRoutingOrderAndSessions preserves existing post-routing session semantics.
func TestBeforeRoutingOrderAndSessions(t *testing.T) {
	s := newSite(t, nil)
	var calls []string
	wrap := func(name string) web.Middleware {
		return func(next web.Handler) web.Handler {
			return func(c *web.Context) error {
				calls = append(calls, name+"+")
				err := next(c)
				calls = append(calls, name+"-")
				return err
			}
		}
	}
	s.BeforeRouting(wrap("early"), func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			_, err := c.Session()
			require.ErrorIs(t, err, web.ErrSessionUnavailable)
			return next(c)
		}
	})
	s.Middleware(wrap("global"), func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			_, err := c.Session()
			require.NoError(t, err)
			return next(c)
		}
	})
	s.Web(func(r *web.Router) {
		r.Group("/group", func(g *web.Router) { g.Get("/page", ok).Middleware(wrap("route")) }).Middleware(wrap("group"))
	})
	h := prepare(t, s)
	w := request(h, "GET", "/group/page", "", nil)
	require.Equal(t, 200, w.Code)
	require.Equal(t, []string{"early+", "global+", "group+", "route+", "route-", "group-", "global-", "early-"}, calls)
	require.PanicsWithValue(t, web.ErrFrozen, func() { s.BeforeRouting(wrap("late")) })
	s = newSite(t, nil)
	s.BeforeRouting(nil)
	_, err := s.Handler(t.Context())
	require.ErrorIs(t, err, web.ErrInvalidRoute)
}

// TestCORSPreflightsAndErrors exercises early CORS responses and downstream failures.
func TestCORSPreflightsAndErrors(t *testing.T) {
	s := newSite(t, nil)
	s.BeforeRouting(middleware.RequestID(), middleware.CORS(cors.Options{AllowedOrigins: []string{"https://allowed.test"}, AllowedMethods: []string{"GET", "POST"}, AllowCredentials: true}))
	s.API("/api", func(r *web.Router) {
		r.Post("/data", ok)
		r.Get("/fail", func(*web.Context) error { return web.Abort(403, "denied") })
	})
	h := prepare(t, s)
	for _, origin := range []string{"https://allowed.test", "https://denied.test"} {
		w := request(h, "OPTIONS", "/api/data", "", map[string]string{"Origin": origin, "Access-Control-Request-Method": "POST"})
		require.Equal(t, 204, w.Code)
		require.NotEmpty(t, w.Header().Get("X-Request-ID"))
		if origin == "https://allowed.test" {
			require.Equal(t, origin, w.Header().Get("Access-Control-Allow-Origin"))
			require.Equal(t, "true", w.Header().Get("Access-Control-Allow-Credentials"))
		} else {
			require.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
		}
	}
	w := request(h, "GET", "/api/fail", "", map[string]string{"Origin": "https://allowed.test"})
	require.Equal(t, 403, w.Code)
	require.Equal(t, "https://allowed.test", w.Header().Get("Access-Control-Allow-Origin"))
	require.JSONEq(t, `{"message":"denied"}`, w.Body.String())
}

// TestContentPolicyAndBodyLimits validates media types before parsing the request body.
func TestContentPolicyAndBodyLimits(t *testing.T) {
	s := newSite(t, nil)
	allowed, err := middleware.AllowContentType("application/json")
	require.NoError(t, err)
	s.BeforeRouting(allowed)
	s.API("/api", func(r *web.Router) {
		r.Post("/body", func(c *web.Context) error {
			if c.Request.ContentLength == 0 {
				return c.NoContent()
			}
			var dst map[string]any
			if err := c.Bind(&dst); err != nil {
				return err
			}
			return c.JSON(200, dst)
		})
	})
	h := prepare(t, s)
	for _, tc := range []struct {
		body, kind string
		length     int64
		status     int
	}{
		{"", "", 0, 204},
		{"{}", "Application/JSON; charset=UTF-8", 2, 200},
		{"{}", "text/plain", 2, 415},
		{"{}", "", -1, 415},
		{"{}", "application/json", -1, 200},
		{"{}", "application/json; bad", 2, 415},
		{`{"data":"` + strings.Repeat("x", 1<<20) + `"}`, "application/json", -1, 413},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/body", strings.NewReader(tc.body))
		r.ContentLength = tc.length
		r.Header.Set("Content-Type", tc.kind)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, tc.status, w.Code, w.Body.String())
	}
}

// TestHeadersConditionalAndValues verifies composition state and request preconditions.
func TestHeadersConditionalAndValues(t *testing.T) {
	s := newSite(t, nil)
	builds, calls := 0, 0
	stateful := func(next web.Handler) web.Handler {
		builds++
		var count int
		return func(c *web.Context) error { count++; calls = count; return next(c) }
	}
	type contextKey struct{}
	s.BeforeRouting(middleware.NoCache(), middleware.SetHeader("X-Test", "yes"), middleware.WithValue(contextKey{}, "value"),
		middleware.Maybe(stateful, func(c *web.Context) bool { return c.Query("skip") == "" }), middleware.If(false, nil))
	s.API("/api", func(r *web.Router) {
		r.Get("/data", func(c *web.Context) error {
			require.Equal(t, "value", c.Request.Context().Value(contextKey{}))
			require.Equal(t, `"version"`, c.Request.Header.Get("If-Match"))
			require.Equal(t, `"other"`, c.Request.Header.Get("If-None-Match"))
			return c.NoContent()
		})
	})
	h := prepare(t, s)
	for _, target := range []string{"/api/data", "/api/data?skip=yes", "/api/data"} {
		w := request(h, "GET", target, "", map[string]string{"If-Match": `"version"`, "If-None-Match": `"other"`})
		require.Equal(t, 204, w.Code)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.Equal(t, "yes", w.Header().Get("X-Test"))
	}
	require.Equal(t, 1, builds)
	require.Equal(t, 2, calls)
	require.Panics(t, func() { middleware.WithValue(nil, 1) })
	require.Panics(t, func() { middleware.WithValue([]string{}, 1) })
}

// TestSunsetHeaders checks independent dates, UTC conversion, and copied link options.
func TestSunsetHeaders(t *testing.T) {
	deprecated := time.Unix(1688169599, 0).In(time.FixedZone("offset", 3*3600))
	sunset := deprecated.Add(24 * time.Hour)
	links := []string{`<https://example.test/migrate>; rel="deprecation"`}
	mw, err := middleware.Sunset(middleware.SunsetOptions{DeprecatedAt: deprecated, SunsetAt: sunset, Links: links})
	require.NoError(t, err)
	links[0] = "changed"
	s := newSite(t, nil)
	s.BeforeRouting(mw)
	s.API("/api", func(r *web.Router) { r.Get("/data", ok) })
	w := request(prepare(t, s), "GET", "/api/data", "", nil)
	require.Equal(t, "@1688169599", w.Header().Get("Deprecation"))
	require.Equal(t, sunset.UTC().Format(http.TimeFormat), w.Header().Get("Sunset"))
	require.Contains(t, w.Header().Get("Link"), "https://example.test/migrate")
}

// TestInvalidOptions checks that configuration failures are distinguishable without panics.
func TestInvalidOptions(t *testing.T) {
	checks := []func() (web.Middleware, error){
		func() (web.Middleware, error) { return middleware.AllowContentType() },
		func() (web.Middleware, error) { return middleware.AllowContentType("not a type") },
		func() (web.Middleware, error) { return middleware.AllowContentType("json") },
		func() (web.Middleware, error) {
			return middleware.RealIP(middleware.RealIPOptions{TrustedProxies: []string{"bad"}})
		},
		func() (web.Middleware, error) { return middleware.Timeout(0) },
		func() (web.Middleware, error) { return middleware.Throttle(middleware.ThrottleOptions{}) },
		func() (web.Middleware, error) {
			return middleware.Throttle(middleware.ThrottleOptions{Limit: 1, BacklogLimit: 1})
		},
		func() (web.Middleware, error) { return middleware.PathRewrite("", "/new") },
		func() (web.Middleware, error) { return middleware.PathRewrite("/old", "/../new") },
		func() (web.Middleware, error) { return middleware.Sunset(middleware.SunsetOptions{}) },
		func() (web.Middleware, error) {
			return middleware.Sunset(middleware.SunsetOptions{DeprecatedAt: time.Unix(2, 0), SunsetAt: time.Unix(1, 0)})
		},
	}
	for _, check := range checks {
		mw, err := check()
		require.Nil(t, mw)
		require.ErrorIs(t, err, middleware.ErrInvalidOptions)
	}
}
