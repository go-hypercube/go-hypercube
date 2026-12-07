package middleware_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/middleware"
	"github.com/stretchr/testify/require"
)

// TestTimeoutPreservesPendingSessionWrites keeps the request context live through
// browser error rendering and the session commit after an unwritten response.
func TestTimeoutPreservesPendingSessionWrites(t *testing.T) {
	for _, scope := range []string{"before-routing", "global", "group", "route"} {
		for _, result := range []string{"validation", "session"} {
			t.Run(scope+"/"+result, func(t *testing.T) {
				s := newSite(t, nil)
				timeout, err := middleware.Timeout(time.Hour)
				require.NoError(t, err)
				switch scope {
				case "before-routing":
					s.BeforeRouting(timeout)
				case "global":
					s.Middleware(timeout)
				}
				var handlerRequest *http.Request
				s.Web(func(r *web.Router) {
					r.Get("/read", func(c *web.Context) error {
						session, err := c.Session()
						if err != nil {
							return err
						}
						if result == "validation" {
							v := session.Flashed("errors")
							if v == "" {
								return c.JSON(http.StatusOK, nil)
							}
							return c.JSON(http.StatusOK, json.RawMessage(v))
						}
						v, found := session.Get("value")
						if !found {
							return c.JSON(http.StatusOK, nil)
						}
						return c.JSON(http.StatusOK, v)
					})
					r.Group("/scoped", func(r *web.Router) {
						if scope == "group" {
							r.Middleware(timeout)
						}
						route := r.Get("/save", func(c *web.Context) error {
							handlerRequest = c.Request
							require.NoError(t, handlerRequest.Context().Err())
							if result == "validation" {
								return &web.ValidationError{Fields: map[string][]web.Violation{"name": {{Code: "required"}}}}
							}
							session, err := c.Session()
							if err != nil {
								return err
							}
							session.Put("value", "saved")
							return nil
						})
						if scope == "route" {
							route.Middleware(timeout)
						}
					})
				})
				h := prepare(t, s)
				w := request(h, "GET", "/scoped/save", "", nil)
				if result == "validation" {
					require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
					require.Equal(t, "/", w.Header().Get("Location"))
				} else {
					require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				}
				require.ErrorIs(t, handlerRequest.Context().Err(), context.Canceled)
				r := httptest.NewRequest(http.MethodGet, "/read", nil)
				for _, cookie := range w.Result().Cookies() {
					r.AddCookie(cookie)
				}
				read := httptest.NewRecorder()
				h.ServeHTTP(read, r)
				require.Equal(t, http.StatusOK, read.Code, read.Body.String())
				if result == "validation" {
					require.JSONEq(t, `{"name":[{"code":"required"}]}`, read.Body.String())
				} else {
					require.JSONEq(t, `"saved"`, read.Body.String())
				}
			})
		}
	}
}

// TestTimeoutDeadlineDuringErrorRendering verifies that retaining the context for
// rendering preserves its deadline rather than detaching it from cancellation.
func TestTimeoutDeadlineDuringErrorRendering(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rendered := false
		s := newSite(t, nil, func(o *web.Options) {
			o.ErrorHandler = func(c *web.Context, _ error) {
				rendered = true
				require.NoError(t, c.Request.Context().Err())
				<-c.Request.Context().Done()
				require.ErrorIs(t, c.Request.Context().Err(), context.DeadlineExceeded)
				require.NoError(t, c.Text(http.StatusGatewayTimeout, "render deadline"))
			}
		})
		timeout, err := middleware.Timeout(time.Second)
		require.NoError(t, err)
		s.API("/api", func(r *web.Router) {
			r.Get("/error", func(*web.Context) error { return web.Abort(http.StatusBadRequest, "invalid") }).Middleware(timeout)
		})
		w := request(prepare(t, s), "GET", "/api/error", "", nil)
		require.True(t, rendered)
		require.Equal(t, http.StatusGatewayTimeout, w.Code)
		require.Equal(t, "render deadline", w.Body.String())
	})
}

// TestTimeoutWithoutRequestState releases its timer when invoked outside the
// framework, where no request completion hook is available to own cancellation.
func TestTimeoutWithoutRequestState(t *testing.T) {
	timeout, err := middleware.Timeout(time.Hour)
	require.NoError(t, err)
	var handlerRequest *http.Request
	handler := timeout(func(c *web.Context) error {
		handlerRequest = c.Request
		require.NoError(t, handlerRequest.Context().Err())
		return nil
	})
	require.NoError(t, handler(&web.Context{Request: httptest.NewRequest(http.MethodGet, "/", nil)}))
	require.ErrorIs(t, handlerRequest.Context().Err(), context.Canceled)
}
