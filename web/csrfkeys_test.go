package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-hypercube/go-hypercube/appkey"
	"github.com/stretchr/testify/require"
)

// TestCSRFKeyRotation preserves pre-rotation forms while rejecting forged submissions.
func TestCSRFKeyRotation(t *testing.T) {
	a := bytes.Repeat([]byte{1}, 32)
	b := bytes.Repeat([]byte{2}, 32)
	old, _ := appkey.New(a)
	next, _ := appkey.New(b, a)
	makeHandler := func(ring *appkey.Ring) http.Handler {
		keys, err := ring.Derive("csrf")
		require.NoError(t, err)
		s := New(testApp(t, nil), WithCSRFKeys(keys), WithDevelopment(true))
		s.Web(func(r *Router) {
			r.Get("/", func(c *Context) error { return c.Text(200, c.CSRFToken()) })
			r.Post("/", ok)
		})
		return prepare(t, s)
	}
	before := makeHandler(old)
	after := makeHandler(next)
	get := httptest.NewRecorder()
	before.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "http://example.com/", nil))
	require.Equal(t, 200, get.Code)
	send := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://example.com/", nil)
		for _, cookie := range get.Result().Cookies() {
			req.AddCookie(cookie)
		}
		req.Header.Set("X-CSRF-Token", token)
		w := httptest.NewRecorder()
		after.ServeHTTP(w, req)
		return w
	}
	w := send(get.Body.String())
	require.Equal(t, 200, w.Code)
	require.NotEmpty(t, w.Result().Cookies())
	require.Equal(t, 403, send("forged").Code)
}
