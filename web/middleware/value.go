package middleware

import (
	"context"
	"reflect"

	"github.com/go-hypercube/go-hypercube/web"
)

// WithValue adds a context value using a copied request. Use a private comparable
// key type to avoid collisions. Like context.WithValue, it panics on invalid keys;
// configuration is checked immediately instead of during request handling.
func WithValue(key, value any) web.Middleware {
	if key == nil || !reflect.TypeOf(key).Comparable() {
		panic("middleware context key must be non-nil and comparable")
	}
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), key, value))
			return next(c)
		}
	}
}
