package middleware

import (
	"strings"

	"github.com/go-hypercube/go-hypercube/web"
)

// StripSlashes removes literal trailing slashes before route matching, preserving
// the root path, query, encoded slash segments, and original request. Mount with
// BeforeRouting; it rewrites internally instead of sending a redirect.
func StripSlashes() web.Middleware {
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			path := c.Request.URL.EscapedPath()
			target := strings.TrimRight(path, "/")
			if target == "" {
				target = "/"
			}
			if target != path {
				if err := replacePath(c, target); err != nil {
					return err
				}
			}
			return next(c)
		}
	}
}
