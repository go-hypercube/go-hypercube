package web

import (
	"net/http"
	"net/url"
	"path"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRootCatchAllURLsRemainLocal covers URL generation and its redirect sink.
func TestRootCatchAllURLsRemainLocal(t *testing.T) {
	s := testSite(t)
	s.API("", func(r *Router) {
		r.Get("/{path...}", func(c *Context) error { return c.Text(200, c.Param("path")) }).Name("catch-all")
		r.Get("/redirect", func(c *Context) error {
			err := c.RedirectRoute("catch-all", map[string]string{"path": c.Query("path")})
			if err != nil {
				require.False(t, c.ResponseStarted())
			}
			return err
		})
	})
	h := prepare(t, s)
	for _, value := range []string{"/outside.example/destination", "//outside.example/destination", "/", "///"} {
		t.Run(value, func(t *testing.T) {
			target, err := s.URL("catch-all", map[string]string{"path": value}, nil)
			require.Error(t, err)
			require.Empty(t, target)
			w := request(h, "GET", "/redirect?"+url.Values{"path": {value}}.Encode(), "", "", nil)
			require.Equal(t, http.StatusInternalServerError, w.Code)
			require.Empty(t, w.Header().Get("Location"))
		})
	}
	for _, value := range []string{"folder/file", "outside.example/destination", `%2Foutside.example/destination`, `\outside.example/destination`, "a?b#c", "../file", "folder//file"} {
		t.Run(value, func(t *testing.T) {
			target, err := s.URL("catch-all", map[string]string{"path": value}, nil)
			require.NoError(t, err)
			parsed, err := url.Parse(target)
			require.NoError(t, err)
			require.Empty(t, parsed.Host)
			require.Empty(t, parsed.Scheme)
			require.Equal(t, "/"+value, parsed.Path)
			w := request(h, "GET", "/redirect?"+url.Values{"path": {value}}.Encode(), "", "", nil)
			require.Equal(t, http.StatusSeeOther, w.Code)
			require.Equal(t, path.Clean(target), w.Header().Get("Location"))
		})
	}
}
