package inspect

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/go-hypercube/go-hypercube/web"
)

// assets are served from the binary and require authorization on every request.
//
//go:embed assets/*
var assets embed.FS

// Authorize decides access to every workbench page, API and asset request.
// It must honor Request.Context and should use application authentication.
// Nil configuration is rejected; development mode never grants access.
type Authorize func(*http.Request) bool

// WatchRequests enables the inspector's selected request previews before preparation.
func (i *Inspector) WatchRequests(s *web.Server) {
	s.ObserveRequests(web.RequestObservationOptions{Headers: i.options.Previews.Headers, Bodies: i.options.Previews.Bodies})
}

// Mount installs an authorized read-only dashboard and JSON API under prefix.
// Register before Handler or Run. The authorizer must be nonnil. Routes use the
// outer dispatch so they remain stateless and do not require a browser session.
func (i *Inspector) Mount(s *web.Server, prefix string, authorize Authorize) error {
	if s == nil || authorize == nil || prefix == "" || prefix == "/" || !strings.HasPrefix(prefix, "/") || path.Clean(prefix) != prefix || strings.ContainsAny(prefix, "{}?#%\\") {
		return ErrInvalidOptions
	}
	i.WatchRequests(s)
	s.SuppressObservations(prefix)
	s.BeforeRouting(func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			if c.Request.URL.Path != prefix && !strings.HasPrefix(c.Request.URL.Path, prefix+"/") {
				return next(c)
			}
			i.serveDashboard(c.Response, c.Request, prefix, authorize)
			return nil
		}
	})
	return nil
}

// serveDashboard authorizes first, applies safe response headers and contains collaborator panics.
func (i *Inspector) serveDashboard(w http.ResponseWriter, r *http.Request, prefix string, authorize Authorize) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	// A failed or panicking authorizer never grants access.
	allowed := false
	func() { defer func() { _ = recover() }(); allowed = authorize(r) }()
	if !allowed {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := context.WithTimeout(eventSuppressed(r.Context()), i.options.Timeout)
	defer cancel()
	relative := strings.TrimPrefix(r.URL.Path, prefix)
	if relative == "" {
		b, _ := assets.ReadFile("assets/index.html")
		html := strings.ReplaceAll(string(b), "./app.", prefix+"/app.")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(html))
		}
		return
	}
	if relative == "/" {
		i.asset(w, r, "index.html")
		return
	}
	if relative == "/app.js" || relative == "/app.css" {
		i.asset(w, r, strings.TrimPrefix(relative, "/"))
		return
	}
	if relative == "/api/diagnostics" {
		writeJSON(w, r, i.Diagnostics(ctx))
		return
	}
	var result any
	var err error
	func() {
		defer func() {
			if recover() != nil {
				err = errors.New("inspection read failed")
			}
		}()
		switch {
		case relative == "/api/entries":
			var q Query
			q, err = dashboardQuery(r)
			if err == nil {
				result, err = i.store.List(ctx, q)
			}
		case strings.HasPrefix(relative, "/api/entries/"):
			segments := strings.Split(strings.TrimPrefix(relative, "/api/entries/"), "/")
			if len(segments) > 2 || segments[0] == "" || len(segments) == 2 && segments[1] != "related" {
				err = ErrNotFound
				return
			}
			var e Entry
			e, err = i.store.Get(ctx, segments[0])
			if err != nil {
				return
			}
			result = e
			if len(segments) == 2 {
				var q Query
				q, err = dashboardQuery(r)
				if err != nil {
					return
				}
				related := r.URL.Query().Get("by")
				if related == "message" {
					q.Related = e.MessageID
				} else {
					q.Related = e.RootID
					if q.Related == "" {
						q.Related = e.ActivityID
					}
				}
				if q.Related == "" {
					result = Page{Entries: []Entry{}}
					return
				}
				result, err = i.store.List(ctx, q)
			}
		default:
			err = ErrNotFound
		}
	}()
	if err != nil || ctx.Err() != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, "Activity is missing, expired, or pruned", http.StatusNotFound)
		case errors.Is(err, ErrInvalidQuery):
			http.Error(w, "Invalid query", http.StatusBadRequest)
		default:
			i.mu.Lock()
			i.stats.StorageFailures++
			i.mu.Unlock()
			http.Error(w, "Inspection history unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	writeJSON(w, r, result)
}

// dashboardQuery validates public filter and continuation parameters.
func dashboardQuery(r *http.Request) (Query, error) {
	values := r.URL.Query()
	q := Query{Category: values.Get("category"), Source: values.Get("source"), Status: values.Get("status"), Search: values.Get("search"), Failures: values.Get("failures") == "true", Related: values.Get("related"), Cursor: values.Get("cursor")}
	if value := values.Get("limit"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil {
			return Query{}, ErrInvalidQuery
		}
		q.Limit = n
	}
	_, _, err := queryCursor(q)
	return q, err
}

// writeJSON uses the standard encoder's HTML escaping, never executable response content.
func writeJSON(w http.ResponseWriter, r *http.Request, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(value)
}

// asset serves only fixed embedded files; captured content is never substituted into HTML.
func (i *Inspector) asset(w http.ResponseWriter, r *http.Request, name string) {
	b, err := assets.ReadFile("assets/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch name {
	case "index.html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case "app.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case "app.css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	}
	if r.Method != http.MethodHead {
		_, _ = w.Write(b)
	}
}
