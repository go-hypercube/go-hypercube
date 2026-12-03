package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-playground/validator/v10"
	"github.com/gorilla/csrf"
	"github.com/gorilla/schema"
)

// Server owns preparation and, when Run is used, serving and application shutdown.
// Externally started workers and injected resources remain caller-owned.
type Server struct {
	*Router
	application *app.App
	options     []Option
	config      Options
	mu          sync.Mutex
	started     bool
	// beforeRouting runs outside route matching and browser session middleware.
	beforeRouting []Middleware
	// apiScopes match prefixes separately so overlapping wildcard scopes can coexist.
	apiScopes []*http.ServeMux
	sessions  *scs.SessionManager
	templates *template.Template
	validator *validator.Validate
	decoder   *schema.Decoder
}

// New creates a server backed by application without booting it or listening.
// Register routes before calling Handler or Run. Preparation reads application
// configuration and applies options in order; each Server can be prepared only once.
func New(application *app.App, options ...Option) *Server {
	return &Server{Router: &Router{registry: &registry{}, source: "application"}, application: application, options: options}
}

// claim reserves the server's single preparation attempt, returning ErrStarted
// when Handler or Run has already claimed it, even if that attempt failed.
func (s *Server) claim() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return ErrStarted
	}
	s.started = true
	return nil
}

// Handler initializes the app and returns an immutable handler. On success the
// caller must drain its server and call application.Shutdown. Preparation failure
// cleans up the app. A Server can be prepared only once (including through Run).
// Repeated calls return ErrStarted. When embedding asynchronous native middleware,
// the caller must also join its callbacks before shutting down the application.
func (s *Server) Handler(ctx context.Context) (http.Handler, error) {
	if err := s.claim(); err != nil {
		return nil, err
	}
	h, err := s.prepare(ctx)
	if err != nil {
		return nil, errors.Join(err, s.cleanup(ctx))
	}
	return h, nil
}

// cleanup shuts down the application with a fresh, bounded context so request
// cancellation cannot skip plugin cleanup. Injected resources remain caller-owned.
func (s *Server) cleanup(ctx context.Context) error {
	if s.application == nil {
		return nil
	}
	timeout := s.config.ShutdownTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	return s.application.Shutdown(cleanup)
}

// prepare applies configuration, boots plugins, collects and freezes routes,
// validates registrations, and builds the handler. Its caller owns cleanup on error.
func (s *Server) prepare(ctx context.Context) (http.Handler, error) {
	if s.application == nil {
		return nil, errors.New("web application is required")
	}
	var err error
	s.config, err = OptionsFromConfig(s.application.Config())
	if err != nil {
		return nil, err
	}
	for _, o := range s.options {
		o(&s.config)
	}
	s.config.CSRFKey = append([]byte(nil), s.config.CSRFKey...)
	if err = s.application.Setup(ctx); err != nil {
		return nil, err
	}
	if err = s.application.Boot(ctx); err != nil {
		return nil, err
	}
	for _, p := range s.application.Plugins() {
		if provider, ok := p.(RouteProvider); ok {
			scope := &Router{registry: s.registry, parent: s.Router, source: p.Name()}
			if err = provider.RegisterRoutes(scope); err != nil {
				return nil, fmt.Errorf("plugin %q routes: %w", p.Name(), err)
			}
		}
	}
	s.registry.mu.Lock()
	s.registry.frozen = true
	s.registry.mu.Unlock()
	browser := false
	for _, r := range s.registry.routes {
		browser = browser || !r.router.api
	}
	if err = s.config.validate(browser); err != nil {
		return nil, err
	}
	s.validator = validator.New(validator.WithRequiredStructEnabled())
	s.validator.RegisterTagNameFunc(validationField)
	s.decoder = schema.NewDecoder()
	s.decoder.IgnoreUnknownKeys(false)
	if browser {
		s.configureSessions()
	}
	if s.config.Templates != nil {
		placeholder := (&Context{}).viewFuncs()
		s.templates = template.New("views").Funcs(placeholder)
		err = fs.WalkDir(s.config.Templates, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".html") {
				return nil
			}
			b, err := fs.ReadFile(s.config.Templates, path)
			if err != nil {
				return err
			}
			_, err = s.templates.New(path).Parse(string(b))
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("parse templates: %w", err)
		}
	}
	for _, middleware := range s.beforeRouting {
		if middleware == nil {
			return nil, fmt.Errorf("%w: nil before-routing middleware", ErrInvalidRoute)
		}
	}
	for _, middleware := range s.middleware {
		if middleware == nil {
			return nil, fmt.Errorf("%w: nil global middleware", ErrInvalidRoute)
		}
	}
	for _, prefix := range s.registry.apiPrefixes {
		pattern := strings.TrimSuffix(prefix, "/")
		if !strings.HasSuffix(pattern, "...}") && !strings.HasSuffix(pattern, "/{$}") {
			pattern += "/"
		}
		scope := http.NewServeMux()
		if err = register(scope, pattern, http.NotFoundHandler()); err != nil {
			return nil, fmt.Errorf("API prefix %q: %w", prefix, err)
		}
		s.apiScopes = append(s.apiScopes, scope)
	}
	mux := http.NewServeMux()
	patterns := map[string]*Route{}
	names := map[string]bool{}
	for _, r := range s.registry.routes {
		if r.handler == nil {
			return nil, fmt.Errorf("%w: %s %s (%s): nil handler", ErrInvalidRoute, r.method, r.path, r.router.source)
		}
		if r.name != "" {
			if names[r.name] {
				return nil, fmt.Errorf("%w: duplicate name %q", ErrInvalidRoute, r.name)
			}
			names[r.name] = true
		}
		pattern := r.method + " " + r.path
		if r.method == "" || strings.ContainsAny(r.method, " \t\r\n") || !strings.HasPrefix(r.path, "/") {
			return nil, fmt.Errorf("%w: %s", ErrInvalidRoute, pattern)
		}
		if strings.HasSuffix(pattern, "/") {
			pattern += "{$}"
		}
		middleware := append(r.router.chain(), r.middleware...)
		for _, m := range middleware {
			if m == nil {
				return nil, fmt.Errorf("%w: nil middleware for %s", ErrInvalidRoute, pattern)
			}
		}
		h := s.endpoint(chain(r.handler, middleware), r.router.api)
		if !r.router.api {
			h = s.loadSession(csrf.Protect(s.config.CSRFKey,
				csrf.Secure(!s.config.Development), csrf.Path("/"), csrf.SameSite(csrf.SameSiteLaxMode), csrf.FieldName("_token"),
				csrf.ErrorHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					s.render(s.newContext(w, r, false), Abort(403, "invalid CSRF token"))
				})),
			)(h))
		}
		if err = register(mux, pattern, h); err != nil {
			return nil, fmt.Errorf("%s: %w", r.router.source, err)
		}
		patterns[pattern] = r
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return s.dispatch(mux, patterns), nil
}

// register installs a ServeMux pattern, converting invalid or conflicting pattern
// panics into errors wrapping ErrInvalidRoute.
func register(mux *http.ServeMux, pattern string, h http.Handler) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%w: %s: %v", ErrInvalidRoute, pattern, p)
		}
	}()
	mux.Handle(pattern, h)
	return nil
}

// configureSessions builds a cache-backed session manager with browser cookie
// defaults and no store cleanup goroutine.
func (s *Server) configureSessions() {
	// scs.New starts a memory-store cleanup goroutine even when the store is
	// immediately replaced. Construct the manager with our store instead.
	s.sessions = &scs.SessionManager{
		Store:    &cacheStore{s.application.Cache(), s.config.SessionPrefix, s.config.StoreTimeout},
		Lifetime: s.config.SessionLifetime,
		Codec:    scs.GobCodec{},
		Cookie: scs.SessionCookie{
			Name: s.config.SessionCookie, Path: "/", HttpOnly: true,
			Secure: !s.config.Development, SameSite: http.SameSiteLaxMode, Persist: true,
		},
	}
}

// newContext wraps w with response status tracking unless it already has that
// wrapper. Browser sessions are attached separately by endpoint.
func (s *Server) newContext(w http.ResponseWriter, r *http.Request, api bool) *Context {
	rw, ok := w.(*responseWriter)
	if !ok {
		rw = &responseWriter{ResponseWriter: w}
	}
	return &Context{Request: r, Response: rw, writer: rw, server: s, api: api}
}

// endpoint adapts a framework handler to net/http, attaching the browser session
// when applicable and rendering returned errors or recovered panics.
func (s *Server) endpoint(h Handler, api bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := s.newContext(w, r, api)
		if !api {
			c.session, _ = r.Context().Value(sessionContextKey{}).(*Session)
			if sw, ok := w.(*sessionWriter); ok {
				// Middleware can replace c.Request after the session was loaded.
				sw.request = func() *http.Request { return c.Request }
				c.bindSessionWriter(sw)
			}
		}
		err := invoke(h, c)
		if err != nil {
			s.render(c, err)
		}
	})
}

// invoke calls h and converts panics into logged errors for response rendering.
// http.ErrAbortHandler is re-panicked to preserve net/http's connection-abort behavior.
func invoke(h Handler, c *Context) (err error) {
	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			c.Logger().Error("HTTP handler panicked", "panic", p, "stack", string(debug.Stack()))
			err = errors.New("HTTP handler panicked")
		}
	}()
	return h(c)
}

// isAPI reports whether r matches a registered API prefix using ServeMux semantics.
// It selects error response defaults when no registered endpoint handles the request.
func (s *Server) isAPI(r *http.Request) bool {
	for _, scope := range s.apiScopes {
		if _, pattern := scope.Handler(r); pattern != "" {
			return true
		}
	}
	return false
}

// render logs err and writes the configured or default error response unless a
// response has already started. Browser validation errors flash fields and redirect;
// API errors use JSON. The default renderer hides unexpected error details behind
// a generic 500 message.
func (s *Server) render(c *Context, err error) {
	if c.beforeRouting {
		c.api = s.isAPI(c.Request)
	}
	c.Logger().Error("HTTP request error", "method", c.Request.Method, "path", c.Request.URL.Path, "error", err)
	if c.writer.status.Load() != 0 {
		return
	}
	// Outer timeout middleware cannot classify errors after this renderer commits.
	// Apply the active request deadline before custom or default error rendering.
	if errors.Is(c.Request.Context().Err(), context.DeadlineExceeded) {
		err = Abort(http.StatusGatewayTimeout, "request timed out")
	}
	// A response may fail while committing its session, after the handler has
	// already prepared success headers but before any bytes reach the client.
	c.Response.Header().Del("Content-Length")
	c.Response.Header().Del("Content-Type")
	c.Response.Header().Del("Content-Disposition")
	c.Response.Header().Del("Content-Range")
	c.Response.Header().Del("Location")
	c.Response.Header().Set("Cache-Control", "no-store")
	if s.config.ErrorHandler != nil {
		s.config.ErrorHandler(c, err)
		return
	}
	status, message := 500, "Internal Server Error"
	var fields map[string][]string
	var he *HTTPError
	var ve *ValidationError
	if errors.As(err, &he) {
		status, message = he.Status, he.Message
		if status < 400 || status > 599 {
			status, message = 500, "Internal Server Error"
		}
	}
	if errors.As(err, &ve) {
		status, message, fields = 422, "Validation failed", ve.Fields
		if !c.api && c.session != nil {
			c.session.Flash("errors", fields)
			if writeErr := c.Redirect(303, safeBack(c.Request)); writeErr != nil {
				c.Logger().Error("write redirect", "error", writeErr)
			}
			return
		}
	}
	var writeErr error
	if c.api {
		payload := map[string]any{"message": message}
		if fields != nil {
			payload["errors"] = fields
		}
		writeErr = c.JSON(status, payload)
	} else {
		writeErr = c.HTML(status, "<!doctype html><title>"+http.StatusText(status)+"</title><h1>"+template.HTMLEscapeString(message)+"</h1>")
	}
	if writeErr != nil {
		c.Logger().Error("write HTTP error", "error", writeErr)
		if c.api && c.writer.status.Load() == 0 {
			// A broken codec must not turn an unwritten error response into a 200.
			c.Response.Header().Set("Content-Type", "text/plain; charset=utf-8")
			if fallbackErr := c.Text(http.StatusInternalServerError, "Internal Server Error"); fallbackErr != nil {
				c.Logger().Error("write fallback HTTP error", "error", fallbackErr)
			}
		}
	}
}

// safeBack returns a local path and query from a same-origin or relative Referer,
// falling back to / for unsafe or malformed targets. Origin checks use the request
// host and TLS state without trusting forwarded headers.
func safeBack(r *http.Request) string {
	u, err := url.Parse(r.Referer())
	if err != nil || u.User != nil {
		return "/"
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if u.IsAbs() && (u.Host != r.Host || u.Scheme != scheme) {
		return "/"
	}
	if u.Host != "" && u.Host != r.Host {
		return "/"
	}
	path := u.EscapedPath()
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(u.Path, "//") || strings.Contains(u.Path, "\\") {
		return "/"
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return path
}

// responseWriter records the first final response status to prevent duplicate
// error responses while allowing informational headers before the final status.
type responseWriter struct {
	// ResponseWriter retains the current response wrappers.
	http.ResponseWriter
	// status is atomic so native callbacks can snapshot commitment safely.
	status atomic.Int32
}

// Unwrap exposes the underlying writer to http.ResponseController.
func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// WriteHeader records a final status or protocol switch and ignores headers
// written after it. Other informational responses do not finalize the status.
func (w *responseWriter) WriteHeader(status int) {
	if w.status.Load() != 0 {
		return
	}
	if status >= 200 || status == 101 {
		w.status.Store(int32(status))
	}
	w.ResponseWriter.WriteHeader(status)
}

// Write records an implicit 200 status if needed before forwarding body bytes.
func (w *responseWriter) Write(b []byte) (int, error) {
	if w.status.Load() == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// FlushError records an implicit 200 status if needed, then flushes through
// http.ResponseController so nested writer wrappers remain supported.
func (w *responseWriter) FlushError() error {
	if w.status.Load() == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Run prepares and owns the application until serving stops. Cancel ctx for a
// graceful shutdown. Normal cancellation returns nil unless cleanup fails.
// It drains HTTP requests before shutting down plugins. If forced cancellation
// cannot stop handlers within a further shutdown timeout, Run returns
// ErrHandlersRunning and leaves application shutdown to the caller after those
// handlers finish. Repeated Handler or Run calls on this server return ErrStarted.
func (s *Server) Run(ctx context.Context) error {
	if err := s.claim(); err != nil {
		return err
	}
	h, err := s.prepare(ctx)
	if err != nil {
		return errors.Join(err, s.cleanup(ctx))
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", s.config.Address)
	if err != nil {
		return errors.Join(fmt.Errorf("listen HTTP: %w", err), s.cleanup(ctx))
	}
	return s.serve(ctx, listener, h)
}

// serve owns the HTTP server and serving goroutine until shutdown. It first
// drains requests, then bounds the wait for forced-canceled handlers and native
// callbacks before cleaning up the application. If they outlive that budget,
// ErrHandlersRunning leaves application cleanup to the caller.
func (s *Server) serve(ctx context.Context, listener net.Listener, h http.Handler) error {
	requests, cancelRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRequests()
	tracker := &requestTracker{done: make(chan struct{})}
	server := &http.Server{Handler: tracker.wrap(h), ReadHeaderTimeout: s.config.ReadHeaderTimeout, ReadTimeout: s.config.ReadTimeout, WriteTimeout: s.config.WriteTimeout, IdleTimeout: s.config.IdleTimeout, BaseContext: func(net.Listener) context.Context { return requests }}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-done:
		done = nil
	}
	requestsDone := tracker.stop()
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.config.ShutdownTimeout)
	shutdownErr := server.Shutdown(shutdown)
	cancel()
	if shutdownErr != nil {
		cancelRequests()
		shutdownErr = errors.Join(shutdownErr, server.Close())
	}
	if done != nil {
		serveErr = <-done
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	// Close does not join handlers. Give canceled handlers a bounded opportunity
	// to finish before releasing the services they may still be using.
	join, cancelJoin := context.WithTimeout(context.WithoutCancel(ctx), s.config.ShutdownTimeout)
	defer cancelJoin()
	select {
	case <-requestsDone:
	case <-join.Done():
		return errors.Join(serveErr, shutdownErr, ErrHandlersRunning)
	}
	return errors.Join(serveErr, shutdownErr, s.cleanup(ctx))
}
