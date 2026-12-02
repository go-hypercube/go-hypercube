package middleware

import "github.com/go-hypercube/go-hypercube/web"

// NoCache sets response headers preventing storage without modifying request
// preconditions such as If-Match or If-None-Match. Handlers may override its policy.
func NoCache() web.Middleware {
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			c.Response.Header().Set("Cache-Control", "no-store")
			c.Response.Header().Set("Pragma", "no-cache")
			c.Response.Header().Set("Expires", "Thu, 01 Jan 1970 00:00:00 GMT")
			return next(c)
		}
	}
}
