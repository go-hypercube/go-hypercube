package web

import "context"

// Info returns a detached snapshot of this route's registration metadata.
func (r *Route) Info() RouteInfo {
	r.router.registry.mu.Lock()
	defer r.router.registry.mu.Unlock()
	return RouteInfo{Method: r.method, Path: r.path, Name: r.name, Source: r.router.source, API: r.router.api}
}

// AfterRoutes appends a synchronous preparation callback. Callbacks run in order
// after all routes are collected, frozen and validated, before serving begins.
// Each receives an independent slice of frozen route handles and must honor ctx.
// An error fails preparation and triggers application cleanup. Nil callbacks fail
// preparation. Registering a callback after freezing panics with ErrFrozen.
func (s *Server) AfterRoutes(fn func(context.Context, []*Route) error) *Server {
	s.mutate(func() { s.afterRoutes = append(s.afterRoutes, fn) })
	return s
}

// Stateless calls fn with an API-mode scope at the current prefix without adding
// an API fallback namespace. Use it for isolated JSON endpoints such as documents
// or diagnostics. Scope and parent middleware still apply.
func (r *Router) Stateless(fn func(*Router)) *Router {
	child := &Router{registry: r.registry, parent: r, prefix: r.prefix, api: true, source: r.source}
	r.mutate(func() {})
	fn(child)
	return child
}
