package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	"github.com/stretchr/testify/require"
)

func TestNativeMiddlewareRetainsState(t *testing.T) {
	s := testSite(t)
	s.API("/api", func(r *Router) {
		r.Get("/limited", ok).Middleware(FromMiddleware(func(next http.Handler) http.Handler {
			var calls atomic.Int32
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) > 1 {
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				next.ServeHTTP(w, r)
			})
		}))
	})
	h := prepare(t, s)
	require.Equal(t, 200, request(h, "GET", "/api/limited", "", "", nil).Code)
	require.Equal(t, 429, request(h, "GET", "/api/limited", "", "", nil).Code)
}

// TestNativeMiddlewareCommitmentPreventsErrorResponses preserves writes made
// before native middleware calls downstream, including through a writer wrapper.
func TestNativeMiddlewareCommitmentPreventsErrorResponses(t *testing.T) {
	for _, mode := range []string{"status", "status-body", "body", "flush", "informational"} {
		for _, panics := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/panic=%t", mode, panics), func(t *testing.T) {
				s := testSite(t)
				s.Middleware(FromMiddleware(func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						switch mode {
						case "status":
							w.WriteHeader(http.StatusAccepted)
						case "status-body":
							w.WriteHeader(http.StatusAccepted)
							_, err := w.Write([]byte("prefix"))
							require.NoError(t, err)
						case "body":
							_, err := w.Write([]byte("prefix"))
							require.NoError(t, err)
						case "flush":
							require.NoError(t, http.NewResponseController(w).Flush())
						case "informational":
							w.WriteHeader(http.StatusEarlyHints)
						}
						// An additional wrapper must retain the earlier commitment.
						next.ServeHTTP(struct{ http.ResponseWriter }{w}, r)
					})
				}))
				s.API("/api", func(r *Router) {
					r.Get("/error", func(*Context) error {
						if panics {
							panic("downstream failed")
						}
						return errors.New("downstream failed")
					})
				})
				w := request(prepare(t, s), "GET", "/api/error", "", "", nil)
				switch mode {
				case "status":
					require.Equal(t, http.StatusAccepted, w.Code)
					require.Empty(t, w.Body.String())
				case "status-body":
					require.Equal(t, http.StatusAccepted, w.Code)
					require.Equal(t, "prefix", w.Body.String())
				case "body":
					require.Equal(t, http.StatusOK, w.Code)
					require.Equal(t, "prefix", w.Body.String())
				case "flush":
					require.Equal(t, http.StatusOK, w.Code)
					require.Empty(t, w.Body.String())
				case "informational":
					require.JSONEq(t, `{"message":"Internal Server Error"}`, w.Body.String())
				}
			})
		}
	}
}

type gzipResponseWriter struct {
	http.ResponseWriter
	writer *gzip.Writer
}

func (w gzipResponseWriter) Write(b []byte) (int, error) { return w.writer.Write(b) }

// TestSessionSaveFailurePreservesWriterEncoding checks encodings outside and inside
// the session boundary when the original response is replaced by a store error.
func TestSessionSaveFailurePreservesWriterEncoding(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, route bool
	}{
		{"before-routing", true, false},
		{"route", false, true},
		{"before-routing-and-route", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := errors.New("store offline")
			s := New(testApp(t, &brokenCache{memorycache.New(), failure}), WithDevelopment(true), WithCSRFKey(bytes.Repeat([]byte("k"), 32)))
			compress := FromMiddleware(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Encoding", "gzip")
					writer := gzip.NewWriter(w)
					defer func() {
						if err := writer.Close(); err != nil {
							require.ErrorIs(t, err, failure)
						}
					}()
					next.ServeHTTP(gzipResponseWriter{w, writer}, r)
				})
			})
			if tc.before {
				s.BeforeRouting(compress)
			}
			s.Web(func(r *Router) {
				route := r.Get("/", func(c *Context) error {
					session, err := c.Session()
					require.NoError(t, err)
					session.Put("x", "y")
					return c.Text(200, "success must not appear")
				})
				if tc.route {
					route.Middleware(compress)
				}
			})
			w := request(prepare(t, s), "GET", "/", "", "", nil)
			require.Equal(t, 500, w.Code)
			body := w.Body.Bytes()
			if tc.before {
				require.Equal(t, "gzip", w.Result().Header.Get("Content-Encoding"))
				reader, err := gzip.NewReader(bytes.NewReader(body))
				require.NoError(t, err)
				defer func() { require.NoError(t, reader.Close()) }()
				body, err = io.ReadAll(reader)
				require.NoError(t, err)
			} else {
				require.Empty(t, w.Result().Header.Get("Content-Encoding"))
			}
			require.Contains(t, string(body), "Internal Server Error")
			require.NotContains(t, string(body), "success must not appear")
			require.NotContains(t, string(body), "store offline")
		})
	}
}

func TestNativeMiddlewareRendersErrorsBeforeClosingWriter(t *testing.T) {
	s := testSite(t)
	s.Middleware(FromMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			writer := gzip.NewWriter(w)
			defer func() { require.NoError(t, writer.Close()) }()
			next.ServeHTTP(gzipResponseWriter{w, writer}, r)
		})
	}))
	s.API("/api", func(r *Router) {
		r.Get("/error", func(*Context) error { return errors.New("private detail") })
		r.Get("/panic", func(*Context) error { panic("private detail") })
		r.Get("/written", func(c *Context) error {
			if err := c.Text(200, "original"); err != nil {
				return err
			}
			return errors.New("too late")
		})
		r.Get("/already-written", func(*Context) error { return errors.New("too late") }).Middleware(
			func(next Handler) Handler {
				return func(c *Context) error {
					if err := c.Text(200, "original"); err != nil {
						return err
					}
					return next(c)
				}
			}, FromMiddleware(func(next http.Handler) http.Handler { return next }),
		)
	})
	h := prepare(t, s)
	for _, tc := range []struct {
		method, path string
		status       int
		body         string
	}{
		{"GET", "/api/error", 500, "Internal Server Error"},
		{"GET", "/api/panic", 500, "Internal Server Error"},
		{"GET", "/api/missing", 404, "Not Found"},
		{"POST", "/api/error", 405, "Method Not Allowed"},
		{"GET", "/api/written", 200, "original"},
		{"GET", "/api/already-written", 200, "original"},
	} {
		t.Run(tc.path+tc.method, func(t *testing.T) {
			w := request(h, tc.method, tc.path, "", "", nil)
			require.Equal(t, tc.status, w.Code)
			require.Equal(t, "gzip", w.Header().Get("Content-Encoding"))
			reader, err := gzip.NewReader(w.Body)
			require.NoError(t, err)
			defer func() { require.NoError(t, reader.Close()) }()
			body, err := io.ReadAll(reader)
			require.NoError(t, err)
			require.Contains(t, string(body), tc.body)
			if tc.status == 200 {
				require.Equal(t, tc.body, string(body))
			}
			require.NotContains(t, string(body), "private detail")
		})
	}
}

func TestNativeTimeoutMiddlewareOwnsCallback(t *testing.T) {
	s := testSite(t)
	s.options = append(s.options, func(o *Options) { o.MaxBodyBytes = 2 << 20 })
	entered, nativeReturned := make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	requestDone := make(chan struct{})
	var temporary string
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.API("/api", func(r *Router) {
		r.Post("/slow", func(c *Context) error {
			file, _, err := c.File("file")
			if err != nil {
				return err
			}
			defer func() {
				if err := file.Close(); err != nil {
					t.Errorf("close upload: %v", err)
				}
			}()
			if disk, ok := file.(*os.File); ok {
				temporary = disk.Name()
			}
			close(entered)
			<-c.Request.Context().Done()
			<-release
			return errors.New("late failure")
		}).Middleware(func(next Handler) Handler {
			return func(c *Context) error {
				original := c.Request
				err := next(c)
				if c.Request != original {
					t.Error("native middleware changed its caller's request")
				}
				return err
			}
		}, FromMiddleware(func(next http.Handler) http.Handler {
			timeout := http.TimeoutHandler(next, time.Hour, "timed out")
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				timeout.ServeHTTP(w, r)
				close(nativeReturned)
			})
		}))
	})
	tracker := &requestTracker{done: make(chan struct{})}
	h := tracker.wrap(prepare(t, s))
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "document.txt")
	require.NoError(t, err)
	_, err = part.Write(bytes.Repeat([]byte{'a'}, (1<<20)+1))
	require.NoError(t, err)
	require.NoError(t, form.Close())
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/slow", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	go func() {
		defer close(requestDone)
		h.ServeHTTP(w, req)
	}()
	t.Cleanup(func() {
		cancel()
		close(release)
		awaitSignal(t, requestDone)
		awaitSignal(t, tracker.stop())
		require.NoFileExists(t, temporary)
		require.Empty(t, w.Body.String())
	})
	awaitSignal(t, entered)
	cancel()
	awaitSignal(t, nativeReturned)
	awaitSignal(t, requestDone)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.FileExists(t, temporary)
	select {
	case <-tracker.stop():
		t.Fatal("request drained while native callback was still running")
	default:
	}
}

func TestNativeMiddlewareIsolatesConcurrentRequests(t *testing.T) {
	type contextKey string
	withValue := func(key contextKey) Middleware {
		return FromMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := context.WithValue(r.Context(), key, r.PathValue("id"))
				next.ServeHTTP(w, r.WithContext(ctx))
			})
		})
	}
	s := testSite(t)
	s.API("/api", func(r *Router) {
		r.Get("/{id}", func(c *Context) error {
			return c.JSON(200, []any{c.Param("id"), c.Request.Context().Value(contextKey("outer")), c.Request.Context().Value(contextKey("inner"))})
		}).Middleware(withValue("outer"), withValue("inner"))
	})
	h := prepare(t, s)
	for i := range 10 {
		id := strconv.Itoa(i)
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			w := request(h, "GET", "/api/"+id, "", "", nil)
			require.Equal(t, 200, w.Code)
			require.JSONEq(t, `["`+id+`","`+id+`","`+id+`"]`, w.Body.String())
		})
	}
}

func TestNativeMiddlewareRejectsCallbacksAfterReturn(t *testing.T) {
	s := testSite(t)
	var later func()
	called := false
	s.API("/api", func(r *Router) {
		r.Get("/late", func(c *Context) error {
			called = true
			return ok(c)
		}).Middleware(FromMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				later = func() { next.ServeHTTP(w, r) }
				w.WriteHeader(http.StatusNoContent)
			})
		}))
	})
	w := request(prepare(t, s), "GET", "/api/late", "", "", nil)
	require.Equal(t, http.StatusNoContent, w.Code)
	require.NotNil(t, later)
	later()
	require.False(t, called)
	require.Empty(t, w.Body.String())
}

func awaitSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for handler")
	}
}
