// Package web provides Hypercube's HTTP routing, browser defaults, and server lifecycle.
package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

var (
	// ErrFrozen is the panic value used when registration changes after preparation
	// has frozen the shared route registry.
	ErrFrozen = errors.New("web routes are frozen")
	// ErrInvalidRoute identifies invalid or conflicting route registrations.
	ErrInvalidRoute = errors.New("invalid web route")
	// ErrRouteNotFound identifies a named URL lookup with no matching route.
	ErrRouteNotFound = errors.New("named route not found")
	// ErrStarted is returned when Handler or Run is called again on the same Server,
	// even if the first call failed during preparation.
	ErrStarted = errors.New("web server has already been prepared or run")
)

type (
	// Handler processes a request and returns an error for the server to render.
	// Return errors before writing to let the renderer choose the response status.
	Handler func(*Context) error
	// Middleware wraps a Handler. The first middleware registered runs outermost.
	Middleware func(Handler) Handler
)

// RouteProvider is an optional interface implemented by application plugins.
// It runs after all plugins boot, before routes are frozen or traffic is accepted.
type RouteProvider interface{ RegisterRoutes(*Router) error }

type registry struct {
	mu          sync.Mutex
	frozen      bool
	routes      []*Route
	apiPrefixes []string
}

// Router is a registration scope. Configure it before preparing the server.
// Mutation after preparation panics with ErrFrozen; request serving is immutable.
type Router struct {
	registry   *registry
	parent     *Router
	prefix     string
	api        bool
	middleware []Middleware
	source     string
}

// Route configures one registered handler's name and middleware before preparation.
// Changes after the shared registry is frozen panic with ErrFrozen.
type Route struct {
	router             *Router
	method, path, name string
	handler            Handler
	middleware         []Middleware
}

// RouteInfo is a detached route-listing entry for tooling.
type RouteInfo struct {
	Method, Path, Name, Source string
	API                        bool
}

// mutate serializes registration changes and panics with ErrFrozen once serving
// configuration has been frozen.
func (r *Router) mutate(fn func()) {
	r.registry.mu.Lock()
	defer r.registry.mu.Unlock()
	if r.registry.frozen {
		panic(ErrFrozen)
	}
	fn()
}

// joinPath joins a nonempty prefix and path with one boundary slash without
// cleaning interior segments or removing a trailing slash.
func joinPath(prefix, path string) string {
	if prefix == "" {
		return path
	}
	return strings.TrimSuffix(prefix, "/") + "/" + strings.TrimPrefix(path, "/")
}

// Group calls fn with a child scope under prefix and returns that scope for
// further configuration. It inherits the parent's browser/API mode and middleware.
func (r *Router) Group(prefix string, fn func(*Router)) *Router {
	child := &Router{registry: r.registry, parent: r, prefix: joinPath(r.prefix, prefix), api: r.api, source: r.source}
	r.mutate(func() {})
	fn(child)
	return child
}

// Web calls fn with a browser scope at the current prefix and returns it.
// Its routes receive sessions and CSRF protection and inherit parent middleware.
func (r *Router) Web(fn func(*Router)) *Router {
	child := &Router{registry: r.registry, parent: r, prefix: r.prefix, source: r.source}
	r.mutate(func() {})
	fn(child)
	return child
}

// API calls fn with a stateless scope under prefix and returns it. Its routes
// skip sessions and CSRF protection, default to JSON errors, and inherit parent
// middleware. API does not install authentication.
func (r *Router) API(prefix string, fn func(*Router)) *Router {
	child := &Router{registry: r.registry, parent: r, prefix: joinPath(r.prefix, prefix), api: true, source: r.source}
	r.mutate(func() { r.registry.apiPrefixes = append(r.registry.apiPrefixes, child.prefix) })
	fn(child)
	return child
}

// Middleware appends middleware to this scope and returns it. Scope middleware
// wraps descendant scopes and route middleware; registration order is outermost first.
func (r *Router) Middleware(m ...Middleware) *Router {
	r.mutate(func() { r.middleware = append(r.middleware, m...) })
	return r
}

// Handle registers h for method and path relative to this scope's prefix.
// Paths use net/http.ServeMux wildcard syntax but trailing slashes match exactly.
// Invalid patterns, conflicting routes, and nil handlers fail server preparation.
func (r *Router) Handle(method, path string, h Handler) *Route {
	route := &Route{router: r, method: method, path: joinPath(r.prefix, path), handler: h}
	r.mutate(func() { r.registry.routes = append(r.registry.routes, route) })
	return route
}

// Get registers a GET route, which also matches HEAD unless a HEAD route overrides it.
func (r *Router) Get(p string, h Handler) *Route { return r.Handle(http.MethodGet, p, h) }

// Post registers a POST route relative to this scope's prefix.
func (r *Router) Post(p string, h Handler) *Route { return r.Handle(http.MethodPost, p, h) }

// Put registers a PUT route relative to this scope's prefix.
func (r *Router) Put(p string, h Handler) *Route { return r.Handle(http.MethodPut, p, h) }

// Patch registers a PATCH route relative to this scope's prefix.
func (r *Router) Patch(p string, h Handler) *Route { return r.Handle(http.MethodPatch, p, h) }

// Delete registers a DELETE route relative to this scope's prefix.
func (r *Router) Delete(p string, h Handler) *Route { return r.Handle(http.MethodDelete, p, h) }

// Head registers a HEAD route relative to this scope's prefix.
func (r *Router) Head(p string, h Handler) *Route { return r.Handle(http.MethodHead, p, h) }

// Options registers an OPTIONS route relative to this scope's prefix.
func (r *Router) Options(p string, h Handler) *Route { return r.Handle(http.MethodOptions, p, h) }

// Redirect registers a GET route that redirects to target with the given status.
// The handler validates the status as described by Context.Redirect.
func (r *Router) Redirect(p, target string, status int) *Route {
	return r.Get(p, func(c *Context) error { return c.Redirect(status, target) })
}

// Name sets the name used for URL generation and returns the route. Nonempty names
// must be unique across the server; duplicates fail preparation.
func (r *Route) Name(name string) *Route { r.router.mutate(func() { r.name = name }); return r }

// Middleware appends middleware to this route and returns it. Route middleware
// runs inside scope middleware, with the first registered wrapper outermost.
func (r *Route) Middleware(m ...Middleware) *Route {
	r.router.mutate(func() { r.middleware = append(r.middleware, m...) })
	return r
}

// Routes returns a detached snapshot of every route in the shared registry,
// in registration order, including routes outside this scope.
func (r *Router) Routes() []RouteInfo {
	r.registry.mu.Lock()
	defer r.registry.mu.Unlock()
	out := make([]RouteInfo, 0, len(r.registry.routes))
	for _, v := range r.registry.routes {
		out = append(out, RouteInfo{v.method, v.path, v.name, v.router.source, v.router.api})
	}
	return out
}

// URL builds a relative URL for a named route anywhere in the shared registry.
// Required path parameters must be nonempty; values are escaped per segment,
// preserving slashes in catch-all parameters. Query parameters are encoded separately.
// Catch-all values must not begin with a slash.
// Unknown names return an error wrapping ErrRouteNotFound.
func (r *Router) URL(name string, params map[string]string, query url.Values) (string, error) {
	r.registry.mu.Lock()
	defer r.registry.mu.Unlock()
	for _, v := range r.registry.routes {
		if v.name == name && name != "" {
			return routeURL(v.path, params, query)
		}
	}
	return "", fmt.Errorf("%w: %s", ErrRouteNotFound, name)
}

// routeURL substitutes required wildcard values into a route path and appends
// encoded query parameters, preserving catch-all path boundaries.
func routeURL(path string, params map[string]string, query url.Values) (string, error) {
	segments := strings.Split(path, "/")
	for i, s := range segments {
		if !strings.HasPrefix(s, "{") {
			continue
		}
		key := strings.TrimSuffix(strings.TrimPrefix(s, "{"), "}")
		if key == "$" {
			segments[i] = ""
			continue
		}
		rest := strings.HasSuffix(key, "...")
		key = strings.TrimSuffix(key, "...")
		value, ok := params[key]
		if !ok || value == "" {
			return "", fmt.Errorf("route parameter %q is required", key)
		}
		if rest {
			if strings.HasPrefix(value, "/") {
				return "", fmt.Errorf("route parameter %q must not start with a slash", key)
			}
			parts := strings.Split(value, "/")
			for j, p := range parts {
				parts[j] = escapeSegment(p)
			}
			segments[i] = strings.Join(parts, "/")
		} else {
			segments[i] = escapeSegment(value)
		}
	}
	result := strings.Join(segments, "/")
	if q := query.Encode(); q != "" {
		result += "?" + q
	}
	return result, nil
}

// escapeSegment escapes a path parameter, including literal dot segments that
// would otherwise be interpreted as path traversal during URL normalization.
func escapeSegment(value string) string {
	if value == "." || value == ".." {
		return strings.ReplaceAll(value, ".", "%2E")
	}
	return url.PathEscape(value)
}

// ResourceHandlers contains explicitly wired controller methods; no model binding occurs.
type ResourceHandlers struct{ Index, Create, Store, Show, Edit, Update, Destroy Handler }

// Resource registers index, create, store, show, edit, update (PUT and PATCH), and
// destroy routes. Item routes use {id}; names use name plus the action, such as
// name.show. Supply every handler. Browser/API mode is inherited from this scope.
func (r *Router) Resource(path, name string, h ResourceHandlers) { r.resource(path, name, h, false) }

// APIResource registers resource routes without the create and edit form routes.
// Supply Index, Store, Show, Update, and Destroy. It inherits this scope's mode;
// register it inside API to omit sessions and CSRF protection.
func (r *Router) APIResource(path, name string, h ResourceHandlers) { r.resource(path, name, h, true) }

// resource registers the shared resource routes, omitting form pages when api is true.
func (r *Router) resource(path, name string, h ResourceHandlers, api bool) {
	r.Get(path, h.Index).Name(name + ".index")
	if !api {
		r.Get(joinPath(path, "create"), h.Create).Name(name + ".create")
	}
	r.Post(path, h.Store).Name(name + ".store")
	item := joinPath(path, "{id}")
	r.Get(item, h.Show).Name(name + ".show")
	if !api {
		r.Get(joinPath(item, "edit"), h.Edit).Name(name + ".edit")
	}
	r.Put(item, h.Update).Name(name + ".update")
	r.Patch(item, h.Update)
	r.Delete(item, h.Destroy).Name(name + ".destroy")
}

// chain wraps h so middleware executes in registration order, outermost first.
func chain(h Handler, m []Middleware) Handler {
	for i := len(m) - 1; i >= 0; i-- {
		h = m[i](h)
	}
	return h
}

// chain collects inherited middleware from the root through this scope.
func (r *Router) chain() []Middleware {
	var m []Middleware
	if r.parent != nil {
		m = r.parent.chain()
	}
	return append(m, r.middleware...)
}

// FromHTTP adapts a native handler without losing request context or path values.
func FromHTTP(h http.Handler) Handler {
	return func(c *Context) error { h.ServeHTTP(c.Response, c.Request); return nil }
}

// FromMiddleware constructs native middleware once per chain. Errors from next
// are rendered before the native writer is finalized and are consumed here.
// Asynchronous middleware must protect its writer after returning (as
// http.TimeoutHandler does); callbacks must honor request cancellation.
// Returning prevents new callbacks and cancels callbacks that are still running.
// Completed browser callbacks retain context through pending session persistence.
// Already-running callbacks retain request resources and are joined by Run during
// shutdown. Callers using Handler must arrange that callback drain themselves.
func FromMiddleware(m func(http.Handler) http.Handler) Middleware {
	return func(next Handler) Handler {
		wrapped := m(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			call := r.Context().Value(middlewareContextKey{}).(*middlewareCall)
			call.mu.Lock()
			if call.closed {
				call.mu.Unlock()
				return
			}
			call.active++
			defer func() {
				call.mu.Lock()
				call.active--
				call.mu.Unlock()
			}()
			if call.lifetime != nil {
				call.lifetime.retain()
				defer call.lifetime.release()
			}
			call.mu.Unlock()
			// Each callback owns its context and status, including when native
			// middleware returns while the callback is still running.
			c := call.base
			c.Request = r
			c.writer = &responseWriter{ResponseWriter: w}
			c.writer.status.Store(call.writer.status.Load())
			c.Response = c.writer
			if parent := c.sessionResponse; parent != nil {
				sw := parent.session
				sw.callbackRequest.Store(r)
				c.bindSessionWriter(sw)
				defer func() {
					if c.Request != r {
						sw.callbackRequest.Store(c.Request)
					}
				}()
			}
			if err := invoke(next, &c); err != nil {
				c.server.render(&c, err)
			}
			// A session attached inside this callback is absent from the outer
			// Context. Finalize it before native callback cancellation, including
			// handlers that leave their response unwritten.
			if c.api && call.base.sessionResponse == nil && c.sessionResponse != nil {
				_ = c.sessionResponse.session.commit()
			}
		}))
		return func(c *Context) error {
			if sw := c.sessionResponse; sw != nil {
				sw.native.Store(true)
				defer sw.native.Store(false)
			}
			lifetime, _ := c.Request.Context().Value(requestLifetimeKey{}).(*requestLifetime)
			call := &middlewareCall{base: *c, writer: c.writer, lifetime: lifetime}
			ctx, cancel := context.WithCancel(c.Request.Context())
			defer func() {
				call.mu.Lock()
				call.closed = true
				active := call.active
				call.mu.Unlock()
				if active == 0 && c.sessionResponse != nil && lifetime != nil {
					lifetime.onDone(cancel)
				} else {
					cancel()
				}
			}()
			r := c.Request.Clone(context.WithValue(ctx, middlewareContextKey{}, call))
			c.trackNativeUploads(r)
			wrapped.ServeHTTP(c.Response, r)
			return nil
		}
	}
}

// middlewareContextKey identifies the owning native middleware invocation.
type middlewareContextKey struct{}

// middlewareCall owns callback admission and the state shared with native middleware.
type middlewareCall struct {
	// base is copied for each callback to isolate handler-local changes.
	base Context
	// writer tracks responses committed by native middleware before its callback.
	writer *responseWriter
	// lifetime retains request resources for callbacks admitted before return.
	lifetime *requestLifetime
	// mu protects callback admission and active counts against native return.
	mu sync.Mutex
	// closed prevents callbacks from starting after native middleware returns.
	closed bool
	// active counts callbacks that need immediate cancellation on native return.
	active int
}
