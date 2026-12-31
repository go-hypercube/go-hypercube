package web

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/preview"
	"github.com/go-hypercube/go-hypercube/observe"
)

// RequestEvent observes the outer request lifecycle without retaining HTTP objects.
type RequestEvent struct {
	// Operation joins request start and final response observations.
	event.Operation
	// Method is the original HTTP request method.
	Method string
	// Route is the registered route pattern, empty for unmatched or early failures.
	Route string
	// Path is the request path, excluding query strings and credentials.
	Path string
	// Status is the final HTTP response status, zero at start.
	Status int
	// RequestID is the application middleware's request correlation identifier.
	RequestID string
	// RequestHeaders contains an explicitly enabled noncredential preview.
	RequestHeaders string
	// ResponseHeaders contains an explicitly enabled noncredential preview.
	ResponseHeaders string
	// RequestBody contains explicitly enabled, sanitized consumed content.
	RequestBody string
	// ResponseBody contains explicitly enabled, sanitized written content.
	ResponseBody string
	// Truncated indicates an omitted malformed or oversized preview.
	Truncated bool
	// Stack is available panic stack information, without request or response objects.
	Stack string
}

// RequestObservationOptions explicitly enables otherwise disabled previews.
type RequestObservationOptions struct {
	// Headers enables bounded noncredential header capture.
	Headers bool
	// Bodies enables bounded previews of bytes actually consumed or written.
	Bodies bool
}

// requestObservationKey locates shared metadata across native middleware callbacks.
type requestObservationKey struct{}

// requestObservation synchronizes snapshot metadata across request participants.
type requestObservation struct {
	// mu protects metadata against native middleware callbacks.
	mu sync.Mutex
	// route is the selected registration pattern.
	route string
	// failure holds detached failure text for redaction by downstream observers.
	failure string
	// stack contains available panic stack information.
	stack string
}

// ObserveRequests configures previews before the server is prepared.
// Request metadata events are published even when both options are false.
func (s *Server) ObserveRequests(options RequestObservationOptions) {
	s.mutate(func() { s.observationOptions = options })
}

// SuppressObservations excludes a route prefix, its logs and nested operations from inspection.
// Register before Handler or Run. Authorization must still protect those routes.
func (s *Server) SuppressObservations(prefix string) {
	s.mutate(func() { s.observationExclusions = append(s.observationExclusions, strings.TrimSuffix(prefix, "/")) })
}

// observationContext starts request activity and marks excluded infrastructure routes.
func (s *Server) observationContext(r *http.Request) (*http.Request, *requestObservation) {
	ctx := event.StartActivity(r.Context())
	excluded := false
	for _, prefix := range s.observationExclusions {
		if r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/") {
			excluded = true
			break
		}
	}
	if excluded {
		ctx = event.Suppress(ctx)
	}
	carrier := map[string]string{}
	for _, key := range []string{"traceparent", "tracestate"} {
		if value := r.Header.Get(key); value != "" && len(value) <= 4096 {
			carrier[key] = value
		}
	}
	ctx = observe.Extract(ctx, s.application.Instrumentation(), carrier)
	ctx = observe.WithInstrumentation(ctx, s.application.Instrumentation())
	state := &requestObservation{}
	return r.WithContext(context.WithValue(ctx, requestObservationKey{}, state)), state
}

// requestRoute records the matched registration rather than a user-supplied URL.
func requestRoute(ctx context.Context, route string) {
	if state, ok := ctx.Value(requestObservationKey{}).(*requestObservation); ok {
		state.mu.Lock()
		state.route = route
		state.mu.Unlock()
	}
}

// requestFailure records detached error and available panic stack information.
func requestFailure(ctx context.Context, failure, stack string) {
	if state, ok := ctx.Value(requestObservationKey{}).(*requestObservation); ok {
		state.mu.Lock()
		state.failure = failure
		if stack != "" {
			state.stack = stack
		}
		state.mu.Unlock()
	}
}

// snapshot copies shared metadata without retaining native callbacks.
func (s *requestObservation) snapshot() (route, failure, stack string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.route, s.failure, s.stack
}

// previewHeaders adds a bounded preview while preserving a previous truncation marker.
func previewHeaders(headers http.Header, truncated *bool) string {
	v, cut := preview.Headers(headers)
	*truncated = *truncated || cut
	return v
}
