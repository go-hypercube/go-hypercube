package web

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestWildcardAPIErrors checks JSON defaults at every stage beneath a wildcard scope.
func TestWildcardAPIErrors(t *testing.T) {
	s := testSite(t)
	s.BeforeRouting(func(next Handler) Handler {
		return func(c *Context) error {
			if c.Query("early") != "" {
				return Abort(503, "early failure")
			}
			return next(c)
		}
	})
	s.API("/tenants/{tenant}/api", func(r *Router) {
		r.Get("/users", func(c *Context) error { return c.JSON(200, c.Param("tenant")) })
		r.Get("/error", func(*Context) error { return Abort(400, "endpoint failure") })
	})
	h := prepare(t, s)
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/tenants/acme/api/users", `"acme"`, 200},
		{"GET", "/tenants/acme/api/error", `{"message":"endpoint failure"}`, 400},
		{"GET", "/tenants/acme/api/missing", `{"message":"Not Found"}`, 404},
		{"POST", "/tenants/acme/api/users", `{"message":"Method Not Allowed"}`, 405},
		{"GET", "/tenants/acme/api/users?early=1", `{"message":"early failure"}`, 503},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			w := request(h, tc.method, tc.path, "", "", nil)
			require.Equal(t, tc.status, w.Code)
			require.Equal(t, "application/json; charset=utf-8", w.Header().Get("Content-Type"))
			require.JSONEq(t, tc.body, w.Body.String())
			if tc.status == http.StatusMethodNotAllowed {
				require.Contains(t, w.Header().Get("Allow"), "GET")
			}
		})
	}
}

// TestAPIPrefixMatching preserves ServeMux wildcard, escaping, and boundary semantics
// for fallback errors, including empty and overlapping API scopes.
func TestAPIPrefixMatching(t *testing.T) {
	for _, tc := range []struct {
		name     string
		prefixes []string
		path     string
		api      bool
		location string
	}{
		{"empty-root", []string{""}, "/missing", true, ""},
		{"slash-root", []string{"/"}, "/missing", true, ""},
		{"trailing-slash", []string{"/api/"}, "/api", true, ""},
		{"prefix-root", []string{"/tenants/{tenant}/api"}, "/tenants/acme/api", true, ""},
		{"prefix-slash", []string{"/tenants/{tenant}/api"}, "/tenants/acme/api/", true, ""},
		{"nested", []string{"/tenants/{tenant}/api"}, "/tenants/acme/api/missing/child", true, ""},
		{"encoded-parameter", []string{"/tenants/{tenant}/api"}, "/tenants/acme%2Fwest/api/missing", true, ""},
		{"encoded-literal", []string{"/tenants/{tenant}/api"}, "/tenants/acme/%61pi/missing", true, ""},
		{"encoded-pattern", []string{"/v%31/{tenant}/api"}, "/v1/acme/api/missing", true, ""},
		{"boundary", []string{"/tenants/{tenant}/api"}, "/tenants/acme/apix/missing", false, ""},
		{"encoded-boundary", []string{"/tenants/{tenant}/api"}, "/tenants/acme/api%2Fmissing", false, ""},
		{"empty-parameter", []string{"/tenants/{tenant}/api"}, "/tenants//api/missing", false, "/tenants/api/missing"},
		{"catch-all", []string{"/files/{path...}"}, "/files/a/b", true, ""},
		{"end-anchor", []string{"/api/{$}"}, "/api/", true, ""},
		{"past-end-anchor", []string{"/api/{$}"}, "/api/missing", false, ""},
		{"overlapping", []string{"/tenants/{tenant}/api", "/tenants/acme/{area}"}, "/tenants/acme/api/missing", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testSite(t)
			for _, prefix := range tc.prefixes {
				s.API(prefix, func(*Router) {})
			}
			w := request(prepare(t, s), "GET", tc.path, "", "", nil)
			if tc.location != "" {
				require.Equal(t, http.StatusTemporaryRedirect, w.Code)
				require.Equal(t, tc.location, w.Header().Get("Location"))
				return
			}
			require.Equal(t, 404, w.Code)
			if tc.api {
				require.Equal(t, "application/json; charset=utf-8", w.Header().Get("Content-Type"))
				require.JSONEq(t, `{"message":"Not Found"}`, w.Body.String())
			} else {
				require.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
			}
		})
	}
}
