package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-hypercube/go-hypercube/session"

	"github.com/go-hypercube/go-hypercube/cache"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	"github.com/stretchr/testify/require"
)

func TestConfiguration(t *testing.T) {
	o, err := OptionsFromConfig(testConfig{"HTTP_ADDR": "127.0.0.1:9090", "HTTP_READ_TIMEOUT": "12s", "HTTP_DEVELOPMENT": "true", "HTTP_MAX_BODY_BYTES": "4096", "APP_KEY": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))})
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1:9090", o.Address)
	require.Equal(t, 12*time.Second, o.ReadTimeout)
	require.True(t, o.Development)
	require.Equal(t, int64(4096), o.MaxBodyBytes)
	require.NoError(t, o.validate(true))
	for key, value := range map[string]string{"HTTP_READ_TIMEOUT": "forever", "HTTP_DEVELOPMENT": "yes", "HTTP_MAX_BODY_BYTES": "bad", "APP_KEY": "invalid!"} {
		t.Run(key, func(t *testing.T) {
			_, err := OptionsFromConfig(testConfig{key: value})
			require.ErrorContains(t, err, key)
		})
	}
	s := New(testApp(t, nil))
	s.Web(func(r *Router) { r.Get("/", ok) })
	_, err = s.Handler(t.Context())
	require.ErrorContains(t, err, "APP_KEY")
	s = testSite(t)
	s.options = append(s.options, func(o *Options) { o.MaxBodyBytes = 0 })
	_, err = s.Handler(t.Context())
	require.Error(t, err)
	s = New(testApp(t, nil), WithAddress("127.0.0.1:9091"))
	s.API("/api", func(r *Router) { r.Get("/", ok) })
	prepare(t, s)
	require.Equal(t, "127.0.0.1:9091", s.config.Address)
}

func TestTemplatesErrorsAndConcurrentExecution(t *testing.T) {
	s := testSite(t)
	s.options = append(s.options, WithTemplates(fstest.MapFS{"bad.html": {Data: []byte(`{{if}}`)}}))
	_, err := s.Handler(t.Context())
	require.ErrorContains(t, err, "parse templates")
	s = testSite(t)
	s.options = append(s.options, WithTemplates(fstest.MapFS{"views.html": {Data: []byte(`{{define "good"}}{{.}}{{end}}{{define "bad"}}prefix{{route "missing"}}{{end}}`)}}))
	s.API("/api", func(r *Router) {
		r.Get("/good", func(c *Context) error { return c.View("good", c.Query("q")) })
		r.Get("/bad", func(c *Context) error { return c.View("bad", nil) })
	})
	h := prepare(t, s)
	w := request(h, "GET", "/api/bad", "", "", nil)
	require.Equal(t, 500, w.Code)
	require.NotContains(t, w.Body.String(), "prefix")
	for range 10 {
		t.Run("parallel", func(t *testing.T) {
			t.Parallel()
			w := request(h, "GET", "/api/good?q=%3Cscript%3E", "", "", nil)
			require.Equal(t, 200, w.Code)
			require.Equal(t, "&lt;script&gt;", w.Body.String())
		})
	}
}

func TestUploadsAndBodyLimit(t *testing.T) {
	s := testSite(t)
	s.options = append(s.options, func(o *Options) { o.MaxBodyBytes = 2 << 20 })
	var temporary string
	s.API("/api", func(r *Router) {
		r.Put("/upload", func(c *Context) error {
			f, header, err := c.File("file")
			if err != nil {
				return err
			}
			defer func() { require.NoError(t, f.Close()) }()
			if disk, ok := f.(*os.File); ok {
				temporary = disk.Name()
			}
			return c.JSON(200, header.Filename)
		})
		r.Post("/native", FromHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := io.ReadAll(r.Body)
			var limit *http.MaxBytesError
			require.ErrorAs(t, err, &limit)
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		})))
	})
	h := prepare(t, s)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "document.txt")
	require.NoError(t, err)
	_, err = part.Write(bytes.Repeat([]byte{'a'}, (1<<20)+1))
	require.NoError(t, err)
	require.NoError(t, form.Close())
	w := request(h, "PUT", "/api/upload", body.String(), form.FormDataContentType(), nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `"document.txt"`, w.Body.String())
	require.NotEmpty(t, temporary)
	_, err = os.Stat(temporary)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Equal(t, 413, request(h, "POST", "/api/native", strings.Repeat("a", (2<<20)+1), "application/octet-stream", nil).Code)
}

func TestNamedURLRoundTrip(t *testing.T) {
	s := testSite(t)
	s.API("/api", func(r *Router) {
		r.Get("/items/{id}", func(c *Context) error { return c.JSON(200, c.Param("id")) }).Name("item")
		r.Get("/files/{path...}", func(c *Context) error { return c.JSON(200, c.Param("path")) }).Name("files")
	})
	h := prepare(t, s)
	for _, value := range []string{"a/b", "..", ".", "space here", "a?b#c", "%2F"} {
		u, err := s.URL("item", map[string]string{"id": value}, nil)
		require.NoError(t, err)
		w := request(h, "GET", u, "", "", nil)
		require.Equal(t, 200, w.Code)
		require.JSONEq(t, `"`+value+`"`, w.Body.String())
	}
	u, err := s.URL("files", map[string]string{"path": "a/b c"}, nil)
	require.NoError(t, err)
	require.Equal(t, "/api/files/a/b%20c", u)
}

type failedReadCache struct{ cache.Cache }

func (c failedReadCache) Get(context.Context, string) (string, error) {
	return "", errors.New("store unavailable")
}

func TestSessionReadFailureAndCookies(t *testing.T) {
	s := New(testApp(t, failedReadCache{memorycache.New()}), WithCSRFKey(bytes.Repeat([]byte{1}, 32)))
	s.Web(func(r *Router) {
		r.Get("/", func(c *Context) error { session, _ := c.Session(); session.Put("value", "test"); return ok(c) })
	})
	h := prepare(t, s)
	w := request(h, "GET", "https://example.com/", "", "", nil)
	require.Equal(t, 200, w.Code)
	cookies := w.Result().Cookies()
	require.NotEmpty(t, cookies)
	for _, cookie := range cookies {
		require.True(t, cookie.HttpOnly)
		require.True(t, cookie.Secure)
		require.Equal(t, http.SameSiteLaxMode, cookie.SameSite)
		require.Equal(t, "/", cookie.Path)
		require.Empty(t, cookie.Domain)
	}
	w = request(h, "GET", "https://example.com/", "", "", cookies)
	require.Equal(t, 500, w.Code)
	require.NotContains(t, w.Body.String(), "store unavailable")
}

func TestSessionStoreExpiryAndCancellation(t *testing.T) {
	mem := memorycache.New()
	store := session.CacheStore{Cache: mem}
	require.NoError(t, store.Save(t.Context(), "token", session.Record{Values: map[string]string{"value": "data"}, ExpiresAt: time.Now().Add(time.Hour)}))
	data, err := store.Load(t.Context(), "token")
	require.NoError(t, err)
	require.Equal(t, "data", data.Values["value"])
	require.NoError(t, store.Save(t.Context(), "token", session.Record{ExpiresAt: time.Now().Add(-time.Second)}))
	_, err = store.Load(t.Context(), "token")
	require.ErrorIs(t, err, session.ErrNotFound)
	provider, err := session.New(session.Options{Store: store})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = provider.Load(ctx, "token")
	require.ErrorIs(t, err, context.Canceled)
}

func TestFlushCommitsSessionAndErrorsDoNotAppend(t *testing.T) {
	s := testSite(t)
	s.Web(func(r *Router) {
		r.Get("/", func(c *Context) error {
			session, _ := c.Session()
			session.Put("value", "test")
			if err := http.NewResponseController(c.Response).Flush(); err != nil {
				return err
			}
			_, err := io.WriteString(c.Response, "stream")
			if err != nil {
				return err
			}
			return errors.New("too late")
		})
	})
	w := request(prepare(t, s), "GET", "/", "", "", nil)
	require.Equal(t, 200, w.Code)
	require.Equal(t, "stream", w.Body.String())
	require.True(t, w.Flushed)
	require.NotEmpty(t, w.Result().Cookies())
}

func TestForcedShutdownJoinsHandlers(t *testing.T) {
	for _, cooperative := range []bool{true, false} {
		name := "cooperative"
		if !cooperative {
			name = "ignores cancellation"
		}
		t.Run(name, func(t *testing.T) {
			entered, finished, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var events []string
			a := testApp(t, nil)
			p := &routesPlugin{name: "slow", events: &events, handler: func(c *Context) error {
				defer close(finished)
				close(entered)
				if cooperative {
					<-c.Request.Context().Done()
				} else {
					<-release
				}
				return c.Request.Context().Err()
			}, shutdown: func() {
				select {
				case <-finished:
				default:
					t.Error("plugins released before handler finished")
				}
			}}
			require.NoError(t, a.UsePlugin(p))
			s := New(a, func(o *Options) { o.ShutdownTimeout = 10 * time.Millisecond })
			h := prepare(t, s)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.serve(ctx, listener, h) }()
			clientDone := make(chan struct{})
			go func() {
				defer close(clientDone)
				client := http.Client{Timeout: time.Second}
				response, err := client.Get("http://" + listener.Addr().String() + "/api/slow")
				if err == nil {
					_ = response.Body.Close()
				}
			}()
			<-entered
			cancel()
			err = <-done
			require.ErrorIs(t, err, context.DeadlineExceeded)
			if cooperative {
				require.NotErrorIs(t, err, ErrHandlersRunning)
				require.Equal(t, "stop:slow", events[len(events)-1])
			} else {
				require.ErrorIs(t, err, ErrHandlersRunning)
				require.NotContains(t, events, "stop:slow")
				close(release)
			}
			<-finished
			<-clientDone
		})
	}
}

type failedListener struct{ err error }

func (l failedListener) Accept() (net.Conn, error) { return nil, l.err }
func (l failedListener) Close() error              { return nil }
func (l failedListener) Addr() net.Addr            { return &net.TCPAddr{} }
func TestServingFailureAndCanceledPreparation(t *testing.T) {
	s := testSite(t)
	h := prepare(t, s)
	failure := errors.New("listener failed")
	require.ErrorIs(t, s.serve(t.Context(), failedListener{failure}, h), failure)
	s = testSite(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := s.Handler(ctx)
	require.ErrorIs(t, err, context.Canceled)
}

func TestGlobalMiddlewareOnUnmatchedRoutes(t *testing.T) {
	s := testSite(t)
	s.Middleware(func(next Handler) Handler {
		return func(c *Context) error { c.Response.Header().Set("X-Global", "yes"); return next(c) }
	})
	s.API("/api", func(r *Router) { r.Get("/exists", ok) })
	h := prepare(t, s)
	for _, tc := range []struct {
		method, path string
		status       int
	}{{"GET", "/missing", 404}, {"POST", "/api/exists", 405}} {
		w := request(h, tc.method, tc.path, "", "", nil)
		require.Equal(t, tc.status, w.Code)
		require.Equal(t, "yes", w.Header().Get("X-Global"))
	}
}

func TestNestedServersHaveIsolatedSessions(t *testing.T) {
	inner := testSite(t)
	inner.options = append(inner.options, func(o *Options) { o.SessionCookie = "inner" })
	inner.Web(func(r *Router) {
		r.Get("/", func(c *Context) error {
			session, _ := c.Session()
			_, present := session.Get("outer")
			require.False(t, present)
			session.Put("inner", "value")
			return ok(c)
		})
	})
	nested := prepare(t, inner)
	outer := testSite(t)
	outer.Web(func(r *Router) {
		r.Get("/", func(c *Context) error {
			session, _ := c.Session()
			session.Put("outer", "value")
			nested.ServeHTTP(c.Response, c.Request)
			_, present := session.Get("inner")
			require.False(t, present)
			return nil
		})
	})
	w := request(prepare(t, outer), "GET", "/", "", "", nil)
	require.Equal(t, 200, w.Code)
	names := map[string]bool{}
	for _, cookie := range w.Result().Cookies() {
		names[cookie.Name] = true
	}
	require.True(t, names["inner"])
	require.True(t, names["hypercube_session"])
}
