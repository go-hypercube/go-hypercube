package middleware

import (
	"fmt"
	"mime"
	"net/http"
	"strings"

	"github.com/go-hypercube/go-hypercube/i18n"

	"github.com/go-hypercube/go-hypercube/web"
)

// SetHeader sets a response header before next runs. Downstream handlers can
// override it; header names and values must be valid HTTP header strings.
func SetHeader(key, value string) web.Middleware {
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			c.Response.Header().Set(key, value)
			return next(c)
		}
	}
}

// AllowContentType restricts nonempty or unknown-length bodies to the supplied
// media types, ignoring parameters and letter case. It never reads the body.
// Known-empty bodies bypass the check. Malformed configuration wraps ErrInvalidOptions;
// rejected requests return a framework-rendered 415 error. Mount before routing
// to reject form content types before the framework parses them.
func AllowContentType(types ...string) (web.Middleware, error) {
	if len(types) == 0 {
		return nil, fmt.Errorf("%w: at least one content type is required", ErrInvalidOptions)
	}
	allowed := make(map[string]bool, len(types))
	for _, value := range types {
		kind, _, err := mime.ParseMediaType(value)
		if err != nil || strings.Count(kind, "/") != 1 || strings.Contains(kind, "*") {
			return nil, fmt.Errorf("%w: invalid content type %q", ErrInvalidOptions, value)
		}
		allowed[strings.ToLower(kind)] = true
	}
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			if c.Request.ContentLength == 0 {
				return next(c)
			}
			kind, _, err := mime.ParseMediaType(c.Request.Header.Get("Content-Type"))
			if err != nil || !allowed[strings.ToLower(kind)] {
				return web.AbortLocalized(http.StatusUnsupportedMediaType, i18n.Message{ID: "web.unsupported_content_type"})
			}
			return next(c)
		}
	}, nil
}
