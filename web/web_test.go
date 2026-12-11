package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/plugin"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	memoryqueue "github.com/go-hypercube/hypercube-queue-memory"
	"github.com/stretchr/testify/require"
)

type testConfig map[string]string

func (c testConfig) Lookup(k string) (string, bool)    { v, ok := c[k]; return v, ok }
func (c testConfig) ReadString(k string) string        { return c[k] }
func (c testConfig) ReadInt(string) (int64, error)     { return 0, nil }
func (c testConfig) ReadFloat(string) (float64, error) { return 0, nil }

// testApp constructs an application with optional dependency overrides.
func testApp(t *testing.T, store cache.Cache, configure ...func(*app.Options)) *app.App {
	t.Helper()
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	if store == nil {
		store = memorycache.New()
	}
	options := &app.Options{Config: testConfig{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Database: db, DatabaseDialect: database.SQLite, Cache: store, Queue: memoryqueue.New()}
	for _, apply := range configure {
		apply(options)
	}
	a, err := app.New(options)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, a.Shutdown(context.Background())) })
	return a
}

// testSite constructs a development server with optional application dependencies.
func testSite(t *testing.T, configure ...func(*app.Options)) *Server {
	t.Helper()
	return New(testApp(t, nil, configure...), WithCSRFKey([]byte(strings.Repeat("k", 32))), WithDevelopment(true))
}

func prepare(t *testing.T, s *Server) http.Handler {
	t.Helper()
	h, err := s.Handler(t.Context())
	require.NoError(t, err)
	return h
}

func request(h http.Handler, method, path, body, kind string, cookies []*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}
func ok(c *Context) error { return c.Text(200, "ok") }
func TestRouting(t *testing.T) {
	s := testSite(t)
	var calls []string
	middleware := func(name string) Middleware {
		return func(next Handler) Handler {
			return func(c *Context) error {
				calls = append(calls, name+"+")
				err := next(c)
				calls = append(calls, name+"-")
				return err
			}
		}
	}
	s.Middleware(middleware("global"))
	s.API("/api", func(r *Router) {
		r.Group("/v1", func(r *Router) {
			r.Get("/users/{id}", func(c *Context) error { return c.JSON(200, c.Param("id")) }).Name("users.show").Middleware(middleware("route"))
		}).Middleware(middleware("group"))
		r.Get("/", ok)
	})
	h := prepare(t, s)
	w := request(h, "GET", "/api/v1/users/42", "", "", nil)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `"42"`, w.Body.String())
	require.Equal(t, []string{"global+", "group+", "route+", "route-", "group-", "global-"}, calls)
	u, err := s.URL("users.show", map[string]string{"id": "a/b"}, url.Values{"x": {"y z"}})
	require.NoError(t, err)
	require.Equal(t, "/api/v1/users/a%2Fb?x=y+z", u)
	_, err = s.URL("users.show", nil, nil)
	require.Error(t, err)
	_, err = s.URL("absent", nil, nil)
	require.ErrorIs(t, err, ErrRouteNotFound)
	w = request(h, "HEAD", "/api/v1/users/42", "", "", nil)
	require.Equal(t, 200, w.Code)
	require.Empty(t, w.Body.String())
	w = request(h, "POST", "/api/v1/users/42", "", "", nil)
	require.Equal(t, 405, w.Code)
	require.Contains(t, w.Header().Get("Allow"), "GET")
	require.Contains(t, w.Body.String(), "message")
	w = request(h, "GET", "/api/unknown", "", "", nil)
	require.Equal(t, 404, w.Code)
	require.PanicsWithValue(t, ErrFrozen, func() { s.Get("/late", ok) })
	_, err = s.Handler(t.Context())
	require.ErrorIs(t, err, ErrStarted)
	list := s.Routes()
	list[0].Name = "changed"
	require.Equal(t, "users.show", s.Routes()[0].Name)
}

func TestInvalidRegistrations(t *testing.T) {
	cases := map[string]func(*Router){
		"duplicate": func(r *Router) { r.Get("/x", ok); r.Get("/x", ok) },
		"conflict":  func(r *Router) { r.Get("/a/{x}", ok); r.Get("/{x}/b", ok) },
		"name":      func(r *Router) { r.Get("/x", ok).Name("x"); r.Post("/x", ok).Name("x") },
		"pattern":   func(r *Router) { r.Get("/a/{bad", ok) },
		"nil":       func(r *Router) { r.Get("/x", nil) },
		"resource":  func(r *Router) { r.Resource("/users", "users", ResourceHandlers{}) },
	}
	for name, define := range cases {
		t.Run(name, func(t *testing.T) {
			s := testSite(t)
			s.API("/api", define)
			_, err := s.Handler(t.Context())
			require.ErrorIs(t, err, ErrInvalidRoute)
		})
	}
}

func TestResourcesAndNativeAdapters(t *testing.T) {
	s := testSite(t)
	handlers := ResourceHandlers{ok, ok, ok, ok, ok, ok, ok}
	s.API("/api", func(r *Router) {
		r.APIResource("/users", "users", handlers)
		r.Get("/native", FromHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Native", r.Header.Get("X-Input"))
			w.WriteHeader(http.StatusNoContent)
		}))).Middleware(FromMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.Header.Set("X-Input", "yes"); next.ServeHTTP(w, r) })
		}))
		r.Get("/stop", func(*Context) error { t.Fatal("must not run"); return nil }).Middleware(func(Handler) Handler { return func(c *Context) error { return Abort(401, "unauthorized") } })
	})
	h := prepare(t, s)
	for _, tc := range []struct{ method, path string }{{"GET", "/api/users"}, {"POST", "/api/users"}, {"GET", "/api/users/1"}, {"PUT", "/api/users/1"}, {"PATCH", "/api/users/1"}, {"DELETE", "/api/users/1"}} {
		require.Equal(t, 200, request(h, tc.method, tc.path, "", "", nil).Code)
	}
	w := request(h, "GET", "/api/native", "", "", nil)
	require.Equal(t, 204, w.Code)
	require.Equal(t, "yes", w.Header().Get("X-Native"))
	require.Equal(t, 401, request(h, "GET", "/api/stop", "", "", nil).Code)
}

func TestBindingAndErrors(t *testing.T) {
	s := testSite(t)
	s.options = append(s.options, func(o *Options) { o.MaxBodyBytes = 128 })
	s.API("/api", func(r *Router) {
		r.Post("/users", func(c *Context) error {
			var in struct {
				Name string `json:"name" schema:"name" validate:"required"`
			}
			if err := c.BindAndValidate(&in); err != nil {
				return err
			}
			return c.JSON(201, in)
		})
		r.Get("/panic", func(*Context) error { panic("private detail") })
		r.Get("/error", func(*Context) error { return errors.New("private detail") })
		r.Get("/written", func(c *Context) error {
			if err := c.Text(200, "original"); err != nil {
				return err
			}
			return errors.New("later")
		})
	})
	h := prepare(t, s)
	for _, tc := range []struct {
		body, kind string
		status     int
	}{{`{"name":"Ada"}`, "application/json", 201}, {`{}`, "application/json", 422}, {`{`, "application/json", 400}, {`{} {}`, "application/json", 400}, {`{"unknown":1}`, "application/json", 400}, {strings.Repeat("x", 129), "application/json", 400}, {`name=Ada`, "application/x-www-form-urlencoded", 201}, {"x", "text/plain", 415}, {`{"name":"` + strings.Repeat("x", 129) + `"}`, "application/json", 413}} {
		w := request(h, "POST", "/api/users", tc.body, tc.kind, nil)
		require.Equal(t, tc.status, w.Code, w.Body.String())
	}
	for _, path := range []string{"/api/panic", "/api/error"} {
		w := request(h, "GET", path, "", "", nil)
		require.Equal(t, 500, w.Code)
		require.NotContains(t, w.Body.String(), "private")
	}
	require.Equal(t, "original", request(h, "GET", "/api/written", "", "", nil).Body.String())
}

func TestValidationPreservesNestedFieldPaths(t *testing.T) {
	type address struct {
		Name string `json:"name" validate:"required"`
	}
	type namedRequest struct {
		Billing  address `json:"billing"`
		Shipping address `json:"shipping"`
	}
	anonymous := struct {
		Billing  address `json:"billing"`
		Shipping address `json:"shipping"`
	}{}
	s := testSite(t)
	prepare(t, s)
	c := s.newContext(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), true)
	for _, value := range []any{namedRequest{}, &namedRequest{}, anonymous, &anonymous} {
		var validation *ValidationError
		require.ErrorAs(t, c.Validate(value), &validation)
		require.Equal(t, map[string][]Violation{
			"billing.name": {{Code: "required"}}, "shipping.name": {{Code: "required"}},
		}, validation.Fields)
	}
}

func TestMixedCaseFormMediaTypes(t *testing.T) {
	s := testSite(t)
	bind := func(c *Context) error {
		var in struct {
			Name string `schema:"name"`
		}
		if err := c.Bind(&in); err != nil {
			return err
		}
		return c.Text(200, in.Name)
	}
	s.API("/api", func(r *Router) { r.Post("/form", bind) })
	s.Web(func(r *Router) {
		r.Get("/token", func(c *Context) error { return c.Text(200, c.CSRFToken()) })
		r.Put("/form", bind)
	})
	h := prepare(t, s)
	token := request(h, "GET", "/token", "", "", nil)
	for _, multipartForm := range []bool{false, true} {
		for _, browser := range []bool{false, true} {
			body, kind := "name=Ada&_method=PUT", "Application/X-Www-Form-Urlencoded; charset=UTF-8"
			if multipartForm {
				var buf bytes.Buffer
				form := multipart.NewWriter(&buf)
				require.NoError(t, form.WriteField("name", "Ada"))
				require.NoError(t, form.WriteField("_method", "PUT"))
				require.NoError(t, form.Close())
				body, kind = buf.String(), "Multipart/Form-Data; boundary="+form.Boundary()
			}
			path := "/api/form"
			if browser {
				path = "/form"
			}
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
			req.Header.Set("Content-Type", kind)
			if browser {
				req.Header.Set("X-CSRF-Token", token.Body.String())
				for _, cookie := range token.Result().Cookies() {
					req.AddCookie(cookie)
				}
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Equal(t, "Ada", w.Body.String())
		}
	}
}

func mergeCookies(old, new []*http.Cookie) []*http.Cookie {
	m := map[string]*http.Cookie{}
	for _, c := range old {
		m[c.Name] = c
	}
	for _, c := range new {
		m[c.Name] = c
	}
	out := make([]*http.Cookie, 0, len(m))
	for _, c := range m {
		out = append(out, c)
	}
	return out
}

func TestBrowserFlow(t *testing.T) {
	s := testSite(t)
	views := fstest.MapFS{"contact.html": {Data: []byte(`{{define "contact"}}<a href="{{route "contact"}}">contact</a>{{csrfField}}<p>{{.}}</p><input value="{{old "name"}}">{{fieldErrors "name"}}{{flash "notice"}}{{end}}`)}}
	s.options = append(s.options, WithTemplates(views))
	s.Web(func(r *Router) {
		r.Get("/contact", func(c *Context) error { return c.View("contact", "<script>bad</script>") }).Name("contact")
		r.Get("/token", func(c *Context) error { return c.Text(200, c.CSRFToken()) })
		r.Post("/contact", func(c *Context) error {
			if err := c.FlashInput("name"); err != nil {
				return err
			}
			var in struct {
				Name string `schema:"name" validate:"required"`
			}
			if err := c.BindAndValidate(&in); err != nil {
				return err
			}
			session, _ := c.Session()
			session.Flash("notice", "saved")
			return c.RedirectRoute("contact", nil)
		})
		r.Delete("/contact", ok)
	})
	h := prepare(t, s)
	tokenResponse := request(h, "GET", "/token", "", "", nil)
	token := tokenResponse.Body.String()
	cookies := tokenResponse.Result().Cookies()
	require.NotEmpty(t, token)
	require.Equal(t, 403, request(h, "POST", "/contact", "name=Ada", "application/x-www-form-urlencoded", cookies).Code)
	form := url.Values{"name": {""}, "_token": {token}}
	w := request(h, "POST", "/contact", form.Encode(), "application/x-www-form-urlencoded", cookies)
	require.Equal(t, 303, w.Code, w.Body.String())
	require.Equal(t, "/", w.Header().Get("Location"))
	cookies = mergeCookies(cookies, w.Result().Cookies())
	w = request(h, "GET", "/contact", "", "", cookies)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "required")
	require.Contains(t, w.Body.String(), "&lt;script&gt;")
	require.Contains(t, w.Body.String(), `name="_token"`)
	cookies = mergeCookies(cookies, w.Result().Cookies())
	w = request(h, "GET", "/contact", "", "", cookies)
	require.NotContains(t, w.Body.String(), "required")
	form.Set("name", "Ada")
	w = request(h, "POST", "/contact", form.Encode(), "application/x-www-form-urlencoded", cookies)
	require.Equal(t, 303, w.Code)
	require.Equal(t, "/contact", w.Header().Get("Location"))
	cookies = mergeCookies(cookies, w.Result().Cookies())
	w = request(h, "GET", "/contact", "", "", cookies)
	require.Contains(t, w.Body.String(), "saved")
	require.Contains(t, w.Body.String(), `value="Ada"`)
	form.Set("_method", "DELETE")
	require.Equal(t, 200, request(h, "POST", "/contact", form.Encode(), "application/x-www-form-urlencoded", cookies).Code)
}

type brokenCache struct {
	cache.Cache
	failure error
}

func (c *brokenCache) Set(context.Context, string, string, time.Duration) error { return c.failure }
func TestSessionSaveFailureSuppressesResponse(t *testing.T) {
	s := New(testApp(t, &brokenCache{memorycache.New(), errors.New("store offline")}), WithDevelopment(true), WithCSRFKey([]byte(strings.Repeat("k", 32))))
	s.Web(func(r *Router) {
		r.Get("/", func(c *Context) error {
			session, _ := c.Session()
			session.Put("x", "y")
			return c.Text(200, "success must not appear")
		})
	})
	w := request(prepare(t, s), "GET", "/", "", "", nil)
	require.Equal(t, 500, w.Code)
	require.NotContains(t, w.Body.String(), "success must not appear")
}

func TestSessionRenewInvalidateAndStateless(t *testing.T) {
	s := testSite(t)
	s.Web(func(r *Router) {
		r.Get("/session", func(c *Context) error {
			session, _ := c.Session()
			switch c.Query("action") {
			case "set":
				session.Put("value", "hello")
			case "renew":
				if err := session.Renew(c.Request.Context()); err != nil {
					return err
				}
			case "destroy":
				if err := session.Invalidate(c.Request.Context()); err != nil {
					return err
				}
			}
			value, found := session.Get("value")
			if !found {
				return c.JSON(200, nil)
			}
			return c.JSON(200, value)
		})
	})
	s.API("/api", func(r *Router) {
		r.Get("/", func(c *Context) error {
			_, err := c.Session()
			require.ErrorIs(t, err, ErrSessionUnavailable)
			return ok(c)
		})
	})
	h := prepare(t, s)
	w := request(h, "GET", "/session?action=set", "", "", nil)
	cookies := w.Result().Cookies()
	old := cookies
	w = request(h, "GET", "/session?action=renew", "", "", cookies)
	require.JSONEq(t, `"hello"`, w.Body.String())
	cookies = mergeCookies(cookies, w.Result().Cookies())
	require.JSONEq(t, `null`, request(h, "GET", "/session", "", "", old).Body.String())
	w = request(h, "GET", "/session?action=destroy", "", "", cookies)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `null`, request(h, "GET", "/session", "", "", cookies).Body.String())
	w = request(h, "GET", "/api/", "", "", nil)
	require.Empty(t, w.Result().Cookies())
}

func TestSafeBack(t *testing.T) {
	for _, ref := range []string{"https://evil.test/", "//evil.test/", "javascript:alert(1)", "/\\evil.test/"} {
		r := httptest.NewRequest(http.MethodPost, "https://good.test/form", nil)
		r.Header.Set("Referer", ref)
		require.Equal(t, "/", safeBack(r))
	}
	r := httptest.NewRequest(http.MethodPost, "https://good.test/form", nil)
	r.TLS = &tls.ConnectionState{}
	r.Header.Set("Referer", "https://good.test/form?q=1")
	require.Equal(t, "/form?q=1", safeBack(r))
}

type routesPlugin struct {
	name     string
	deps     []plugin.DependencyDesc
	events   *[]string
	routeErr error
	handler  Handler
	shutdown func()
}

func (p *routesPlugin) Name() string                          { return p.name }
func (p *routesPlugin) Version() string                       { return "v1.0.0" }
func (p *routesPlugin) Dependencies() []plugin.DependencyDesc { return p.deps }
func (p *routesPlugin) Register(context.Context, *plugin.App) (*plugin.Registration, error) {
	return &plugin.Registration{}, nil
}

func (p *routesPlugin) Boot(context.Context, *plugin.App) error {
	*p.events = append(*p.events, "boot:"+p.name)
	return nil
}

func (p *routesPlugin) RegisterRoutes(r *Router) error {
	*p.events = append(*p.events, "routes:"+p.name)
	if p.routeErr != nil {
		return p.routeErr
	}
	r.API("/api", func(r *Router) { r.Get("/"+p.name, p.handler) })
	return nil
}

func (p *routesPlugin) Shutdown(context.Context, *plugin.App) error {
	if p.shutdown != nil {
		p.shutdown()
	}
	*p.events = append(*p.events, "stop:"+p.name)
	return nil
}

func TestPluginRoutesAndStartupCleanup(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(string(rune('0'+boolInt(fail))), func(t *testing.T) {
			a := testApp(t, nil)
			var events []string
			first := &routesPlugin{name: "a", events: &events, handler: ok}
			second := &routesPlugin{name: "b", events: &events, handler: ok, deps: []plugin.DependencyDesc{{ID: "a"}}}
			sentinel := errors.New("routes failed")
			if fail {
				second.routeErr = sentinel
			}
			require.NoError(t, a.UsePlugin(second, first))
			s := New(a)
			h, err := s.Handler(t.Context())
			if fail {
				require.ErrorIs(t, err, sentinel)
				require.Equal(t, []string{"boot:a", "boot:b", "routes:a", "routes:b", "stop:b", "stop:a"}, events)
			} else {
				require.NoError(t, err)
				require.Equal(t, []string{"boot:a", "boot:b", "routes:a", "routes:b"}, events)
				require.Equal(t, 200, request(h, "GET", "/api/a", "", "", nil).Code)
			}
		})
	}
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func TestDrainBeforePluginShutdown(t *testing.T) {
	a := testApp(t, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	var events []string
	p := &routesPlugin{name: "slow", events: &events, handler: func(c *Context) error { close(entered); <-release; return ok(c) }, shutdown: func() {
		select {
		case <-release:
		default:
			t.Error("shutdown before request released")
		}
	}}
	require.NoError(t, a.UsePlugin(p))
	s := New(a)
	h := prepare(t, s)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx, listener, h) }()
	response := make(chan error, 1)
	go func() {
		client := http.Client{Timeout: 5 * time.Second}
		r, err := client.Get("http://" + listener.Addr().String() + "/api/slow")
		if err == nil {
			_, err = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
		}
		response <- err
	}()
	<-entered
	cancel()
	close(release)
	require.NoError(t, <-response)
	require.NoError(t, <-done)
	require.Equal(t, "stop:slow", events[len(events)-1])
}

func TestConcurrentPreparationAndListenerFailure(t *testing.T) {
	s := New(testApp(t, nil))
	s.API("/api", func(r *Router) { r.Get("/", ok) })
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := s.Handler(t.Context()); results <- err }()
	}
	wg.Wait()
	close(results)
	success, rejected := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else {
			require.ErrorIs(t, err, ErrStarted)
			rejected++
		}
	}
	require.Equal(t, 1, success)
	require.Equal(t, 1, rejected)
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { require.NoError(t, occupied.Close()) }()
	a := testApp(t, nil)
	var events []string
	require.NoError(t, a.UsePlugin(&routesPlugin{name: "x", events: &events, handler: ok}))
	other := New(a, WithAddress(occupied.Addr().String()))
	require.Error(t, other.Run(t.Context()))
	require.Equal(t, "stop:x", events[len(events)-1])
	require.ErrorIs(t, other.Run(t.Context()), ErrStarted)
}

// sessionString extracts a value when a test separately establishes its presence.
func sessionString(s *Session, key string) string { v, _ := s.Get(key); return v }
