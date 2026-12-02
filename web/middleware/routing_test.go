package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/middleware"
	"github.com/rs/cors"
	"github.com/stretchr/testify/require"
)

// TestTrustedProxyResolution rejects spoofing while preserving full addresses and socket peers.
func TestTrustedProxyResolution(t *testing.T) {
	for _, tc := range []struct {
		name, peer, forwarded, real, want string
		proxies                           []string
	}{
		{"untrusted", "198.51.100.1:80", "203.0.113.1", "", "198.51.100.1", []string{"192.0.2.0/24"}},
		{"trust-none", "192.0.2.1:80", "203.0.113.1", "", "192.0.2.1", nil},
		{"chain", "192.0.2.1:80", "203.0.113.1, 198.51.100.9, 192.0.2.2", "", "198.51.100.9", []string{"192.0.2.0/24"}},
		{"trusted-chain", "192.0.2.1:80", "203.0.113.1, 192.0.2.2", "", "203.0.113.1", []string{"192.0.2.0/24"}},
		{"malformed", "192.0.2.1:80", "bad, 192.0.2.2", "203.0.113.1", "192.0.2.1", []string{"192.0.2.0/24"}},
		{"single", "192.0.2.1:80", "", "203.0.113.1", "203.0.113.1", []string{"192.0.2.0/24"}},
		{"ipv6", "[2001:db8:1::1]:80", "2001:db8:2::1234", "", "2001:db8:2::1234", []string{"2001:db8:1::/64"}},
		{"mapped", "[::ffff:192.0.2.1]:80", "::ffff:203.0.113.1", "", "203.0.113.1", []string{"::ffff:192.0.2.0/120"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mw, err := middleware.RealIP(middleware.RealIPOptions{TrustedProxies: tc.proxies})
			require.NoError(t, err)
			s := newSite(t, nil)
			s.BeforeRouting(mw)
			s.API("/api", func(r *web.Router) {
				r.Get("/ip", func(c *web.Context) error {
					require.Equal(t, tc.peer, c.Request.RemoteAddr)
					return c.Text(200, c.ClientIP().String())
				})
			})
			r := httptest.NewRequest(http.MethodGet, "/api/ip", nil)
			r.RemoteAddr = tc.peer
			r.Header.Set("X-Forwarded-For", tc.forwarded)
			r.Header.Set("X-Real-IP", tc.real)
			w := httptest.NewRecorder()
			prepare(t, s).ServeHTTP(w, r)
			require.Equal(t, 200, w.Code)
			require.Equal(t, tc.want, w.Body.String())
			require.Equal(t, tc.peer, r.RemoteAddr)
		})
	}
}

// TestPathRewritingBeforeMatching checks prefix boundaries, escaping, queries, and immutability.
func TestPathRewritingBeforeMatching(t *testing.T) {
	for _, tc := range []struct {
		name, old, new, target, want string
		status                       int
	}{
		{"ordinary", "/v1", "/api", "/v1/users/42?q=1", "42|1", 200},
		{"encoded-suffix", "/v1", "/api", "/v1/users/a%2Fb?q=1", "a/b|1", 200},
		{"encoded-prefix", "/v1", "/api", "/%761/users/42?q=1", "42|1", 200},
		{"boundary", "/v1", "/api", "/v10/users/42?q=1", "", 404},
		{"encoded-boundary", "/v1", "/api", "/v1%2Fusers/42?q=1", "", 404},
		{"remove", "/v1", "", "/v1/api/users/42?q=1", "42|1", 200},
		{"root", "/", "/api", "/users/42?q=1", "42|1", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mw, err := middleware.PathRewrite(tc.old, tc.new)
			require.NoError(t, err)
			s := newSite(t, nil)
			s.BeforeRouting(mw, middleware.StripSlashes())
			s.API("/api", func(r *web.Router) {
				r.Get("/users/{id}", func(c *web.Context) error { return c.Text(200, c.Param("id")+"|"+c.Query("q")) })
			})
			r := httptest.NewRequest(http.MethodGet, tc.target, nil)
			original := r.URL.String()
			w := httptest.NewRecorder()
			prepare(t, s).ServeHTTP(w, r)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Equal(t, original, r.URL.String())
			require.Equal(t, tc.target, r.RequestURI)
			if tc.status == 200 {
				require.Equal(t, tc.want, w.Body.String())
			}
		})
	}
}

// TestStripSlashesPreservesRoot verifies internal rewriting without canonical redirects.
func TestStripSlashesPreservesRoot(t *testing.T) {
	s := newSite(t, nil)
	s.BeforeRouting(middleware.StripSlashes())
	s.API("", func(r *web.Router) {
		r.Get("/", ok)
		r.Get("/item/{id}", func(c *web.Context) error { return c.Text(200, c.Param("id")) })
	})
	h := prepare(t, s)
	for target, want := range map[string]string{"/": "ok", "/item/name///": "name", "/item/a%2Fb/": "a/b", "/item/a%2F": "a/"} {
		w := request(h, "GET", target, "", nil)
		require.Equal(t, 200, w.Code)
		require.Equal(t, want, w.Body.String())
		require.Empty(t, w.Header().Get("Location"))
	}
}

// TestRewrittenEarlyErrorsUseAPIDefaults ensures native adapters preserve stage information.
func TestRewrittenEarlyErrorsUseAPIDefaults(t *testing.T) {
	s := newSite(t, nil)
	rewrite, err := middleware.PathRewrite("/old", "/api")
	require.NoError(t, err)
	allowed, err := middleware.AllowContentType("application/json")
	require.NoError(t, err)
	s.BeforeRouting(middleware.CORS(cors.Options{}), rewrite, allowed)
	s.API("/api", func(r *web.Router) { r.Post("/body", ok) })
	w := request(prepare(t, s), "POST", "/old/body", "data", map[string]string{"Content-Type": "text/plain"})
	require.Equal(t, 415, w.Code)
	require.Equal(t, "application/json; charset=utf-8", w.Header().Get("Content-Type"))
}
