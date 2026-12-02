package middleware

import "github.com/go-hypercube/go-hypercube/web"

// Maybe applies middleware when predicate accepts a request. The wrapped handler
// is constructed once per chain, preserving middleware state across requests.
// Middleware and predicate must be non-nil.
func Maybe(middleware web.Middleware, predicate func(*web.Context) bool) web.Middleware {
	return func(next web.Handler) web.Handler {
		wrapped := middleware(next)
		return func(c *web.Context) error {
			if predicate(c) {
				return wrapped(c)
			}
			return next(c)
		}
	}
}

// If selects middleware at configuration time. A disabled middleware is not
// constructed, and may be nil; an enabled middleware must be non-nil.
func If(enabled bool, middleware web.Middleware) web.Middleware {
	if enabled {
		return middleware
	}
	return func(next web.Handler) web.Handler { return next }
}
