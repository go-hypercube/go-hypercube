package web

import (
	"log/slog"
	"net/http"
	"net/netip"

	"github.com/go-hypercube/go-hypercube/event"

	"github.com/go-hypercube/go-hypercube/web/internal/requeststate"
)

// RequestID returns the correlation ID installed by RequestID middleware, or empty.
func (c *Context) RequestID() string {
	if state := requeststate.FromContext(c.Request.Context()); state != nil {
		return state.ID()
	}
	return ""
}

// ClientIP returns the resolved client address, initially the socket peer. Proxy
// headers affect it only when trusted-proxy middleware has explicitly resolved them.
func (c *Context) ClientIP() netip.Addr {
	if state := requeststate.FromContext(c.Request.Context()); state != nil {
		return state.IP()
	}
	return requeststate.PeerIP(c.Request.RemoteAddr)
}

// Logger returns the application logger enriched with the current request ID and
// client IP. Metadata is shared safely with admitted native middleware callbacks.
func (c *Context) Logger() *slog.Logger {
	base := c.server.application.Logger()
	if state := requeststate.FromContext(c.Request.Context()); state != nil {
		return state.Logger(base)
	}
	return base
}

// ResponseStarted reports whether a final response or protocol switch has been
// committed. Middleware can use it to avoid replacing an already written response.
func (c *Context) ResponseStarted() bool { return c.writer != nil && c.writer.status.Load() != 0 }

// trackUploads registers cleanup against shared state, not a request pointer that
// may be replaced by middleware. Each form is removed once after native callbacks exit.
func (c *Context) trackUploads() {
	c.trackRequestUploads(c.Request)
}

// trackRequestUploads also covers forms parsed by native middleware on its own
// request clone, including when it returns without invoking the framework handler.
func (c *Context) trackRequestUploads(r *http.Request) {
	if state := requeststate.FromContext(r.Context()); state != nil {
		base := c.server.application.Logger()
		state.TrackForm(r.MultipartForm, func(err error) {
			state.Logger(base).Error("remove upload files", "error", err)
		})
	}
}

// trackNativeUploads inspects a native request clone only after all admitted
// callbacks finish, avoiding concurrent reads while an asynchronous callback is
// still assigning its parsed form. TrackForm deduplicates framework registrations.
func (c *Context) trackNativeUploads(r *http.Request) {
	if state := requeststate.FromContext(r.Context()); state != nil {
		base := c.server.application.Logger()
		state.OnDone(func() {
			state.TrackForm(r.MultipartForm, func(err error) {
				state.Logger(base).Error("remove upload files", "error", err)
			})
		})
	}
}

// Events returns the host event client for explicit request diagnostics.
func (c *Context) Events() *event.Client { return c.server.application.Events() }
