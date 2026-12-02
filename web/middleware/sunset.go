package middleware

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-hypercube/go-hypercube/web"
)

// SunsetOptions describes independent deprecation and expected unavailability dates.
type SunsetOptions struct {
	// DeprecatedAt sets Deprecation when nonzero; it may precede SunsetAt.
	DeprecatedAt time.Time
	// SunsetAt sets Sunset when nonzero and cannot precede DeprecatedAt.
	SunsetAt time.Time
	// Links holds preformatted Link field values, such as a rel="deprecation" URL.
	Links []string
}

// Sunset adds deprecation information without changing route availability.
// Deprecation uses RFC 9745's structured date; Sunset uses RFC 8594's HTTP date.
// At least one date is required; invalid options wrap ErrInvalidOptions.
func Sunset(options SunsetOptions) (web.Middleware, error) {
	if options.DeprecatedAt.IsZero() && options.SunsetAt.IsZero() {
		return nil, fmt.Errorf("%w: deprecation or sunset date is required", ErrInvalidOptions)
	}
	if !options.DeprecatedAt.IsZero() && !options.SunsetAt.IsZero() && options.SunsetAt.Before(options.DeprecatedAt) {
		return nil, fmt.Errorf("%w: sunset cannot precede deprecation", ErrInvalidOptions)
	}
	links := append([]string(nil), options.Links...)
	for _, link := range links {
		if strings.ContainsAny(link, "\r\n") {
			return nil, fmt.Errorf("%w: invalid Link header", ErrInvalidOptions)
		}
	}
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			if !options.DeprecatedAt.IsZero() {
				c.Response.Header().Set("Deprecation", "@"+strconv.FormatInt(options.DeprecatedAt.Unix(), 10))
			}
			if !options.SunsetAt.IsZero() {
				c.Response.Header().Set("Sunset", options.SunsetAt.UTC().Format(http.TimeFormat))
			}
			for _, link := range links {
				c.Response.Header().Add("Link", link)
			}
			return next(c)
		}
	}, nil
}
