package web

import (
	"context"
	"errors"
	"net/http"
	"sync"
)

// ErrHandlersRunning means forced cancellation did not stop all handlers within
// the shutdown budget. Plugin cleanup is deferred to the caller, who must wait
// for those handlers before calling application.Shutdown.
var ErrHandlersRunning = errors.New("HTTP handlers still running; application cleanup deferred")

// requestTracker joins handlers even after http.Server.Close, which closes
// connections but does not wait for their handlers to return.
type requestTracker struct {
	// reject responds using immutable services after admission has stopped.
	reject   http.Handler
	mu       sync.Mutex
	active   int
	stopping bool
	done     chan struct{}
}

// wrap tracks each admitted request until its handler and native callbacks finish.
// Requests arriving after stop receive 503 without reaching next.
func (t *requestTracker) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.mu.Lock()
		if t.stopping {
			t.mu.Unlock()
			if t.reject != nil {
				t.reject.ServeHTTP(w, r)
			} else {
				http.Error(w, "Server shutting down", http.StatusServiceUnavailable)
			}
			return
		}
		t.active++
		t.mu.Unlock()
		lifetime := &requestLifetime{active: 1}
		lifetime.onDone(func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			t.active--
			if t.stopping && t.active == 0 {
				close(t.done)
			}
		})
		defer lifetime.release()
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestLifetimeKey{}, lifetime)))
	})
}

type requestLifetimeKey struct{}

// requestLifetime retains request resources until the HTTP handler and all
// admitted native middleware callbacks finish, without delaying the response.
// The last participant performs cleanup; no background cleanup goroutine is needed.
type requestLifetime struct {
	mu      sync.Mutex
	active  int
	cleanup []func()
}

// retain adds a participant before its owner releases the lifetime. Every retain
// must be paired with a release; a completed lifetime must not be retained again.
func (l *requestLifetime) retain() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active++
}

// onDone registers cleanup while the lifetime is active. Callbacks run in reverse
// registration order when the last participant releases its reference.
func (l *requestLifetime) onDone(fn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cleanup = append(l.cleanup, fn)
}

// release drops one participant and runs cleanup outside the lock when the last
// participant finishes. It must be called once for each owned reference.
func (l *requestLifetime) release() {
	l.mu.Lock()
	l.active--
	if l.active != 0 {
		l.mu.Unlock()
		return
	}
	cleanup := l.cleanup
	l.cleanup = nil
	l.mu.Unlock()
	for i := len(cleanup) - 1; i >= 0; i-- {
		cleanup[i]()
	}
}

// stop rejects future requests and returns a channel that closes after all
// admitted request lifetimes finish. Repeated calls return the same channel.
func (t *requestTracker) stop() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.stopping {
		t.stopping = true
		if t.active == 0 {
			close(t.done)
		}
	}
	return t.done
}
