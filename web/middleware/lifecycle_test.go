package middleware_test

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/middleware"
	"github.com/stretchr/testify/require"
)

// TestConcurrentRequestMetadata verifies independent state through native request clones.
func TestConcurrentRequestMetadata(t *testing.T) {
	s := newSite(t, nil)
	proxy, err := middleware.RealIP(middleware.RealIPOptions{TrustedProxies: []string{"192.0.2.0/24"}})
	require.NoError(t, err)
	s.BeforeRouting(middleware.RequestID(), web.FromMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(w, r.Clone(r.Context())) })
	}), proxy)
	s.API("/api", func(r *web.Router) {
		r.Get("/metadata", func(c *web.Context) error { return c.Text(200, c.RequestID()+"|"+c.ClientIP().String()) })
	})
	h := prepare(t, s)
	var group sync.WaitGroup
	for i := range 20 {
		group.Go(func() {
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
			ip := fmt.Sprintf("203.0.113.%d", i+1)
			r := httptest.NewRequest(http.MethodGet, "/api/metadata", nil)
			r.RemoteAddr = "192.0.2.1:8000"
			r.Header.Set("X-Request-ID", id)
			r.Header.Set("X-Forwarded-For", ip)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			require.Equal(t, 200, w.Code)
			require.Equal(t, id+"|"+ip, w.Body.String())
		})
	}
	group.Wait()
}

// TestUploadCleanupAcrossEarlyClones includes native middleware that parses then short-circuits.
func TestUploadCleanupAcrossEarlyClones(t *testing.T) {
	for _, native := range []bool{false, true} {
		s := newSite(t, nil, func(o *web.Options) { o.MaxBodyBytes = 2 << 20 })
		rewrite, err := middleware.PathRewrite("/old", "/api")
		require.NoError(t, err)
		s.BeforeRouting(middleware.RequestID(), rewrite)
		var temporary string
		t.Cleanup(func() {
			if temporary != "" {
				_ = os.Remove(temporary)
			}
		})
		if native {
			s.BeforeRouting(web.FromMiddleware(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					require.NoError(t, r.ParseMultipartForm(1))
					file, _, err := r.FormFile("file")
					require.NoError(t, err)
					temporary = file.(*os.File).Name()
					require.NoError(t, file.Close())
					w.WriteHeader(http.StatusNoContent)
				})
			}))
		}
		s.API("/api", func(r *web.Router) {
			r.Post("/upload", func(c *web.Context) error {
				file, _, err := c.File("file")
				if err != nil {
					return err
				}
				temporary = file.(*os.File).Name()
				if err := file.Close(); err != nil {
					return err
				}
				return c.NoContent()
			})
		})
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		part, err := form.CreateFormFile("file", "document.txt")
		require.NoError(t, err)
		_, err = part.Write([]byte(strings.Repeat("a", (1<<20)+1)))
		require.NoError(t, err)
		require.NoError(t, form.Close())
		r := httptest.NewRequest(http.MethodPost, "/old/upload", &body)
		r.Header.Set("Content-Type", form.FormDataContentType())
		w := httptest.NewRecorder()
		prepare(t, s).ServeHTTP(w, r)
		require.Equal(t, 204, w.Code, w.Body.String())
		require.NotEmpty(t, temporary)
		require.NoFileExists(t, temporary)
	}
}
