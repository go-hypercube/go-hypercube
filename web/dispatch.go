package web

import (
	"context"
	"mime"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/go-hypercube/go-hypercube/internal/preview"
	"github.com/go-hypercube/go-hypercube/observe"

	"github.com/go-hypercube/go-hypercube/web/internal/requeststate"
	"github.com/gorilla/csrf"
)

// BeforeRouting appends request middleware that runs before form parsing and route
// matching, outside browser sessions and CSRF. Body limits, recovery, logging, and
// cleanup still enclose the chain. Registration order is outermost first; changes
// after preparation panic with ErrFrozen, like other route configuration.
func (s *Server) BeforeRouting(m ...Middleware) *Server {
	s.mutate(func() { s.beforeRouting = append(s.beforeRouting, m...) })
	return s
}

// dispatch surrounds the early middleware and routing stages with request ownership,
// recovery, logging, and body limits. Chains are built once during preparation.
func (s *Server) dispatch(mux *http.ServeMux, patterns map[string]*Route) http.Handler {
	routes := s.routeRequests(mux, patterns)
	early := chain(func(c *Context) error {
		routes.ServeHTTP(c.Response, c.Request)
		return nil
	}, s.beforeRouting)
	localized := func(c *Context) error {
		s.localizeRequest(c)
		return early(c)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, observed := s.observationContext(r)
		ctx, span := observe.Start(r.Context(), s.application.Instrumentation(), observe.Operation{Component: "http", Name: "request", Kind: observe.KindServer, Method: r.Method})
		r = r.WithContext(ctx)
		result := observe.Result{Outcome: observe.OutcomeError, ErrorClass: "request_aborted"}
		defer func() {
			if value := recover(); value != nil {
				result.Outcome, result.ErrorClass = observe.OutcomeError, "panic"
				span.End(result)
				panic(value)
			}
			span.End(result)
		}()
		started := time.Now()
		a := event.ActivityFrom(r.Context())
		snapshot := RequestEvent{Operation: event.Operation{ID: a.ID, Action: "request", Status: event.Started}, Method: r.Method, Path: r.URL.Path}
		_ = s.application.Events().Publish(r.Context(), snapshot)
		rw := &responseWriter{ResponseWriter: w}
		var requestBody, responseBody *preview.Buffer
		if s.observationOptions.Bodies && !event.Suppressed(r.Context()) {
			requestBody = &preview.Buffer{}
			responseBody = &preview.Buffer{}
			rw.capture = responseBody
			if r.Body != nil {
				r.Body = &preview.Body{ReadCloser: r.Body, Buffer: requestBody}
			}
		}
		if s.observationOptions.Headers {
			snapshot.RequestHeaders = previewHeaders(r.Header, &snapshot.Truncated)
		}
		lifetime, ok := r.Context().Value(requestLifetimeKey{}).(*requestLifetime)
		if !ok {
			lifetime = &requestLifetime{active: 1}
			r = r.WithContext(context.WithValue(r.Context(), requestLifetimeKey{}, lifetime))
			defer lifetime.release()
		}
		ctx, state, created := requeststate.Ensure(r.Context(), r.RemoteAddr)
		if created {
			lifetime.onDone(state.Complete)
		}
		r = r.WithContext(ctx)
		r.Body = http.MaxBytesReader(rw, r.Body, s.config.MaxBodyBytes)
		if s.config.Development {
			r = csrf.PlaintextHTTPRequest(r)
		}
		c := s.newContext(rw, r, s.isAPI(r))
		c.beforeRouting = true
		c.trackUploads()
		defer func() {
			panicValue := recover()
			status := rw.status.Load()
			if status == 0 && panicValue == nil {
				status = http.StatusOK
			}
			snapshot.Route, snapshot.Error, snapshot.Stack = observed.snapshot()
			if panicValue != nil {
				snapshot.Error = "HTTP request aborted"
				snapshot.Stack = string(debug.Stack())
			}
			snapshot.RequestID = state.ID()
			snapshot.Status = int(status)
			snapshot.Operation.Status = event.Completed
			if status >= 500 || snapshot.Error != "" {
				snapshot.Operation.Status = event.Failed
			}
			result = observe.Result{Outcome: observe.OutcomeSuccess, Route: snapshot.Route, Status: int(status)}
			if snapshot.Operation.Status == event.Failed {
				result.Outcome, result.ErrorClass = observe.OutcomeError, "http_error"
			}
			snapshot.Duration = time.Since(started)
			if s.observationOptions.Headers {
				snapshot.ResponseHeaders = previewHeaders(rw.Header(), &snapshot.Truncated)
			}
			if requestBody != nil {
				v, cut := requestBody.Text(r.Header.Get("Content-Type"))
				snapshot.RequestBody = v
				snapshot.Truncated = snapshot.Truncated || cut
			}
			if responseBody != nil {
				v, cut := responseBody.Text(rw.Header().Get("Content-Type"))
				snapshot.ResponseBody = v
				snapshot.Truncated = snapshot.Truncated || cut
			}
			_ = s.application.Events().Publish(r.Context(), snapshot)
			c.Logger().InfoContext(c.Request.Context(), "HTTP request", "method", r.Method, "path", r.URL.Path, "status", status, "duration", time.Since(started))
			if panicValue != nil {
				panic(panicValue)
			}
		}()
		if err := invoke(localized, c); err != nil {
			s.render(c, err)
		}
	})
}

// routeRequests applies browser method overrides and ServeMux matching. Existing
// global, group, and route middleware remains inside this routing stage.
func (s *Server) routeRequests(mux *http.ServeMux, patterns map[string]*Route) http.Handler {
	notFound := chain(func(*Context) error { return AbortLocalized(http.StatusNotFound, i18n.Message{ID: "web.not_found"}) }, s.middleware)
	notAllowed := chain(func(*Context) error {
		return AbortLocalized(http.StatusMethodNotAllowed, i18n.Message{ID: "web.method_not_allowed"})
	}, s.middleware)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if kind == "application/x-www-form-urlencoded" || kind == "multipart/form-data" {
			c := s.newContext(w, r, s.isAPI(r))
			if err := c.parseForm(); err != nil {
				s.render(c, err)
				return
			}
			method := strings.ToUpper(r.PostForm.Get("_method"))
			if r.Method == http.MethodPost && (method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete) {
				probe := r.Clone(r.Context())
				probe.Method = method
				_, pattern := mux.Handler(probe)
				if route := patterns[pattern]; route != nil && !route.router.api {
					r.Method = method
				}
			}
		}
		generated, pattern := mux.Handler(r)
		if route := patterns[pattern]; route != nil {
			requestRoute(r.Context(), route.path)
		}
		if pattern == "" {
			// ServeMux also generates path-cleaning redirects without a pattern.
			rec := httptest.NewRecorder()
			generated.ServeHTTP(rec, r)
			if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
				generated.ServeHTTP(w, r)
				return
			}
			if allow := rec.Header().Get("Allow"); allow != "" {
				w.Header().Set("Allow", allow)
			}
			c := s.newContext(w, r, s.isAPI(r))
			fallthroughHandler := notFound
			if rec.Code == http.StatusMethodNotAllowed {
				fallthroughHandler = notAllowed
			}
			if err := invoke(fallthroughHandler, c); err != nil {
				s.render(c, err)
			}
			return
		}
		mux.ServeHTTP(w, r)
	})
}
