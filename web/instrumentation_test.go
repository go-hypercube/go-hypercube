package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/observe"
	"github.com/stretchr/testify/require"
)

// requestTraceKey locates test propagation state in the request context.
type requestTraceKey struct{}

// requestObserver records synchronous request and nested view spans.
type requestObserver struct {
	// records retains scopes until assertions finish.
	records []*requestScope
	// extracted records only the carrier supplied for extraction.
	extracted map[string]string
}

// requestScope retains selected metadata for a completed request operation.
type requestScope struct {
	// operation is copied at Start.
	operation observe.Operation
	// parent identifies the incoming or enclosing test operation.
	parent string
	// result is copied at End.
	result observe.Result
	// ends counts terminal calls.
	ends int
}

// Start creates a scope and marks the returned request context.
func (o *requestObserver) Start(ctx context.Context, op observe.Operation) (context.Context, observe.Scope) {
	parent, _ := ctx.Value(requestTraceKey{}).(string)
	scope := &requestScope{operation: op, parent: parent}
	o.records = append(o.records, scope)
	return context.WithValue(ctx, requestTraceKey{}, op.Component), scope
}

// Extract records and restores a supplied W3C propagation carrier.
func (o *requestObserver) Extract(ctx context.Context, c map[string]string) context.Context {
	o.extracted = c
	return context.WithValue(ctx, requestTraceKey{}, c["traceparent"])
}

// Inject is unused by request-only tests.
func (*requestObserver) Inject(context.Context, map[string]string) {}

// Event accepts scalar stage metadata.
func (*requestScope) Event(observe.Stage) {}

// End records terminal metadata.
func (s *requestScope) End(result observe.Result) { s.result = result; s.ends++ }

// TestRequestInstrumentationCoversEarlyMiddlewareRenderingAndRecovery verifies request ownership.
func TestRequestInstrumentationCoversEarlyMiddlewareRenderingAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		name       string
		path       string
		early      bool
		panicValue any
		want       int
		route      string
	}{
		{name: "view", path: "/items/SECRET", want: 200, route: "/items/{id}"},
		{name: "early failure", path: "/items/SECRET", early: true, want: 429},
		{name: "panic", path: "/panic/SECRET", panicValue: "SECRET panic", want: 500, route: "/panic/{id}"},
		{name: "abort", path: "/panic/SECRET", panicValue: http.ErrAbortHandler, want: 0, route: "/panic/{id}"},
		{name: "missing", path: "/SECRET", want: 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observer := &requestObserver{}
			a, err := app.New(&app.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Instrumentation: observer})
			require.NoError(t, err)
			s := New(a, WithTemplates(fstest.MapFS{"page.html": {Data: []byte(`{{define "page"}}ok{{end}}`)}}))
			s.BeforeRouting(func(next Handler) Handler {
				return func(c *Context) error {
					require.Equal(t, "http", c.Request.Context().Value(requestTraceKey{}), "extraction and span must precede early middleware")
					require.Equal(t, 0, observer.records[0].ends)
					if tc.early {
						return Abort(429, "SECRET error")
					}
					return next(c)
				}
			})
			s.API("", func(r *Router) {
				r.Get("/items/{id}", func(c *Context) error { return c.View("page", nil) })
				r.Get("/panic/{id}", func(*Context) error { panic(tc.panicValue) })
			})
			handler, err := s.Handler(t.Context())
			require.NoError(t, err)
			observer.records = nil
			request := httptest.NewRequest(http.MethodGet, tc.path+"?token=SECRET", nil)
			request.Header.Set("traceparent", "remote-parent")
			request.Header.Set("tracestate", "vendor=parent")
			request.Header.Set("Authorization", "SECRET credential")
			response := httptest.NewRecorder()
			if tc.panicValue == http.ErrAbortHandler {
				require.PanicsWithValue(t, http.ErrAbortHandler, func() { handler.ServeHTTP(response, request) })
			} else {
				handler.ServeHTTP(response, request)
				require.Equal(t, tc.want, response.Code)
			}
			require.Equal(t, map[string]string{"traceparent": "remote-parent", "tracestate": "vendor=parent"}, observer.extracted)
			require.NotEmpty(t, observer.records)
			scope := observer.records[0]
			require.Equal(t, "remote-parent", scope.parent)
			require.Equal(t, observe.KindServer, scope.operation.Kind)
			require.Equal(t, tc.route, scope.result.Route)
			require.Equal(t, tc.want, scope.result.Status)
			require.Equal(t, 1, scope.ends)
			if tc.name == "view" {
				require.Len(t, observer.records, 2)
				view := observer.records[1]
				require.Equal(t, "view", view.operation.Component)
				require.Equal(t, "http", view.parent)
				require.Equal(t, 1, view.ends)
			}
			for _, record := range observer.records {
				require.NotContains(t, fmt.Sprint(record), "SECRET")
			}
			require.NoError(t, a.Shutdown(t.Context()))
		})
	}
}

// TestSuppressedRequestInstrumentation verifies infrastructure routes stay out of production observers.
func TestSuppressedRequestInstrumentation(t *testing.T) {
	observer := &requestObserver{}
	a, err := app.New(&app.Options{Logger: slog.Default(), Instrumentation: observer})
	require.NoError(t, err)
	s := New(a)
	s.SuppressObservations("/inspect")
	s.API("", func(r *Router) { r.Get("/inspect", func(c *Context) error { return c.NoContent() }) })
	handler, err := s.Handler(t.Context())
	require.NoError(t, err)
	observer.records = nil
	request := httptest.NewRequest(http.MethodGet, "/inspect", nil)
	request.Header.Set("traceparent", "remote")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	require.Equal(t, 204, response.Code)
	require.Empty(t, observer.records)
	require.Nil(t, observer.extracted)
	require.NoError(t, a.Shutdown(t.Context()))
}
