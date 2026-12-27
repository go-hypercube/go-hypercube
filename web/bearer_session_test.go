package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestBearerSessions verifies explicit issuance and opt-in API data persistence.
func TestBearerSessions(t *testing.T) {
	s := testSite(t)
	provider := s.application.Sessions()
	data, err := provider.Create(t.Context())
	require.NoError(t, err)
	data.Put("name", "first")
	token, err := data.Save(t.Context())
	require.NoError(t, err)
	middleware, err := BearerSessions(provider)
	require.NoError(t, err)
	s.API("/api", func(r *Router) {
		r.Get("/data", func(c *Context) error {
			current, err := c.Session()
			if err != nil {
				return err
			}
			current.Put("name", "second")
			return nil
		}).Middleware(middleware)
	})
	h := prepare(t, s)
	for _, credential := range []string{"", "Bearer bad", "Bearer " + token} {
		req := httptest.NewRequest(http.MethodGet, "/api/data", nil)
		req.Header.Set("Authorization", credential)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if credential == "Bearer "+token {
			require.Equal(t, 200, w.Code)
		} else {
			require.Equal(t, 401, w.Code)
		}
		require.Empty(t, w.Result().Cookies())
	}
	loaded, err := provider.Load(t.Context(), token)
	require.NoError(t, err)
	value, _ := loaded.Get("name")
	require.Equal(t, "second", value)
}

// TestAPISessionInsideNativeMiddleware persists data attached in a native callback
// even when the endpoint returns without writing response headers or a body.
func TestAPISessionInsideNativeMiddleware(t *testing.T) {
	for _, inside := range []bool{false, true} {
		t.Run(map[bool]string{false: "outside", true: "inside"}[inside], func(t *testing.T) {
			s := testSite(t)
			provider := s.application.Sessions()
			data, err := provider.Create(t.Context())
			require.NoError(t, err)
			token, err := data.Save(t.Context())
			require.NoError(t, err)
			attach := func(next Handler) Handler {
				return func(c *Context) error {
					loaded, err := provider.Load(c.Request.Context(), token)
					if err != nil {
						return err
					}
					if err := c.UseSession(loaded); err != nil {
						return err
					}
					return next(c)
				}
			}
			native := FromMiddleware(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(w, r) })
			})
			middleware := []Middleware{attach, native}
			if inside {
				middleware = []Middleware{native, attach}
			}
			s.API("/api", func(r *Router) {
				r.Get("/data", func(c *Context) error {
					loaded, err := c.Session()
					if err != nil {
						return err
					}
					loaded.Put("value", "saved")
					return nil
				}).Middleware(middleware...)
			})
			w := httptest.NewRecorder()
			prepare(t, s).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/data", nil))
			require.Equal(t, http.StatusOK, w.Code)
			require.Empty(t, w.Result().Cookies())
			loaded, err := provider.Load(t.Context(), token)
			require.NoError(t, err)
			value, _ := loaded.Get("value")
			require.Equal(t, "saved", value)
		})
	}
}
