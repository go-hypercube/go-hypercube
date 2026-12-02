package middleware

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/go-hypercube/go-hypercube/web"
)

// PathRewrite replaces a leading path prefix at literal segment boundaries.
// Mount with BeforeRouting. Prefixes are decoded paths; oldPrefix must be absolute,
// while an empty newPrefix removes it. Queries, original requests, and escaped
// suffix segments are preserved. Invalid prefixes wrap ErrInvalidOptions.
func PathRewrite(oldPrefix, newPrefix string) (web.Middleware, error) {
	oldParts, err := prefixParts(oldPrefix, false)
	if err != nil {
		return nil, err
	}
	newParts, err := prefixParts(newPrefix, true)
	if err != nil {
		return nil, err
	}
	for i, part := range newParts {
		newParts[i] = url.PathEscape(part)
	}
	return func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			parts := strings.Split(c.Request.URL.EscapedPath(), "/")
			if len(parts) < len(oldParts)+1 {
				return next(c)
			}
			for i, expected := range oldParts {
				part, err := url.PathUnescape(parts[i+1])
				if err != nil || part != expected {
					return next(c)
				}
			}
			target := "/" + strings.Join(newParts, "/")
			suffix := strings.Join(parts[len(oldParts)+1:], "/")
			if suffix != "" || len(parts) > len(oldParts)+1 {
				if len(newParts) > 0 {
					target += "/"
				}
				target += suffix
			}
			if err := replacePath(c, target); err != nil {
				return err
			}
			return next(c)
		}
	}, nil
}

// prefixParts validates a literal prefix without traversal, query, or fragment syntax.
func prefixParts(value string, allowEmpty bool) ([]string, error) {
	if value == "" && allowEmpty {
		return nil, nil
	}
	if !strings.HasPrefix(value, "/") || strings.ContainsAny(value, "?#") {
		return nil, fmt.Errorf("%w: rewrite prefix must be an absolute path", ErrInvalidOptions)
	}
	value = strings.TrimRight(value, "/")
	if value == "" {
		return nil, nil
	}
	parts := strings.Split(value[1:], "/")
	for _, part := range parts {
		if part == "." || part == ".." || part == "" {
			return nil, fmt.Errorf("%w: rewrite prefix contains an empty or dot segment", ErrInvalidOptions)
		}
	}
	return parts, nil
}

// replacePath installs a cloned URL with consistent decoded and escaped path fields.
func replacePath(c *web.Context, escaped string) error {
	path, err := url.PathUnescape(escaped)
	if err != nil {
		return fmt.Errorf("decode rewritten path: %w", err)
	}
	r := c.Request.Clone(c.Request.Context())
	r.URL.Path, r.URL.RawPath = path, escaped
	c.Request = r
	return nil
}
