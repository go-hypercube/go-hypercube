package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-hypercube/go-hypercube/session"
)

// ErrSessionUnavailable means this request has no attached session.
var ErrSessionUnavailable = errors.New("session unavailable on stateless route")

// sessionContextKey identifies the browser session loaded for this request.
type sessionContextKey struct{}

// Session stores string data through the shared session provider.
type Session = session.Session

// loadSession commits before the first final response. Unlike a middleware that
// reports a store error then continues writing, a failed commit suppresses the
// original body entirely.
func (s *Server) loadSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Cookie")
		token := ""
		if cookie, err := r.Cookie(s.config.SessionCookie); err == nil {
			token = cookie.Value
		}
		loaded, err := s.sessions.Load(r.Context(), token)
		if errors.Is(err, session.ErrInvalidToken) || errors.Is(err, session.ErrNotFound) {
			loaded, err = s.sessions.Create(r.Context())
		}
		if err != nil {
			s.render(s.newContext(w, r, false), err)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), sessionContextKey{}, loaded))
		sw := &sessionWriter{
			ResponseWriter: w, server: s, request: func() *http.Request { return r }, session: loaded, cookie: true,
			contentEncoding: append([]string(nil), w.Header().Values("Content-Encoding")...),
		}
		next.ServeHTTP(sw, r)
		_ = sw.commit()
	})
}

// sessionWriter commits session changes before final response headers, body
// writes, or flushes, suppressing the original response if persistence fails.
type sessionWriter struct {
	http.ResponseWriter
	server *Server
	// request supplies the current handler request, including middleware contexts.
	request func() *http.Request
	// activeRequest snapshots the innermost callback request during a response write.
	activeRequest atomic.Pointer[http.Request]
	// callbackRequest retains the last callback request for implicit persistence.
	callbackRequest atomic.Pointer[http.Request]
	session         *Session
	// cookie selects browser credential delivery; API session data never sets cookies.
	cookie bool
	// once serializes persistence with callbacks that outlive native middleware.
	once sync.Once
	err  error
	// contentEncoding retains encodings applied by writers outside the session layer.
	contentEncoding []string
}

// Unwrap exposes the underlying writer to http.ResponseController.
func (w *sessionWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// commit persists modified sessions and updates or expires the cookie at most
// once. A store failure renders an error through the underlying writer and is
// remembered so later response writes fail without appending their content.
func (w *sessionWriter) commit() error {
	w.once.Do(w.save)
	return w.err
}

// save persists once using an immutable snapshot of the active callback request,
// so finalization never reads a concurrently running callback's mutable Context.
func (w *sessionWriter) save() {
	r := w.activeRequest.Load()
	if r == nil {
		r = w.callbackRequest.Load()
	}
	if r == nil {
		r = w.request()
	}
	if w.session.Changed() {
		token := ""
		if !w.session.Destroyed() {
			token, w.err = w.session.Save(r.Context())
		}
		if w.err == nil && w.cookie {
			cookie := &http.Cookie{Name: w.server.config.SessionCookie, Value: token, Path: "/", HttpOnly: true, Secure: !w.server.config.Development, SameSite: http.SameSiteLaxMode}
			if w.session.Destroyed() {
				cookie.MaxAge = -1
				cookie.Expires = time.Unix(1, 0)
			} else {
				cookie.Expires = w.session.Deadline().UTC()
				cookie.MaxAge = max(1, int(time.Until(cookie.Expires).Seconds()))
			}
			http.SetCookie(w.ResponseWriter, cookie)
		}
	}
	if w.err != nil {
		// Inner transforming writers are bypassed, but outer writers still encode
		// this error. Restore the encoding from before the inner middleware ran.
		header := w.Header()
		header.Del("Content-Encoding")
		for _, encoding := range w.contentEncoding {
			header.Add("Content-Encoding", encoding)
		}
		w.server.render(w.server.newContext(w.ResponseWriter, r, !w.cookie), fmt.Errorf("save session: %w", w.err))
	}
}

// bindSessionWriter tracks this invocation's request without sharing its mutable
// Context with another native callback or the session finalizer.
func (c *Context) bindSessionWriter(sw *sessionWriter) {
	c.sessionResponse = &sessionRequestWriter{
		ResponseWriter: c.writer.ResponseWriter,
		session:        sw,
		request:        func() *http.Request { return c.Request },
	}
	c.writer.ResponseWriter = c.sessionResponse
}

// sessionRequestWriter carries a callback's request through opaque native writers
// without moving persistence ahead of their buffered or transformed response.
type sessionRequestWriter struct {
	// ResponseWriter retains the callback's native response wrappers.
	http.ResponseWriter
	// session owns the shared, once-only persistence operation.
	session *sessionWriter
	// request is read only by this invocation's response writes.
	request func() *http.Request
	// native preserves callback snapshots while native middleware forwards buffers.
	native atomic.Bool
}

// Unwrap exposes native writer capabilities to http.ResponseController.
func (w *sessionRequestWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// useRequest snapshots the innermost writer's request until its write returns.
// Outer wrappers leave that snapshot intact when the write passes through them.
func (w *sessionRequestWriter) useRequest() func() {
	if w.native.Load() || w.session.activeRequest.Load() != nil {
		return func() {}
	}
	r := w.request()
	if !w.session.activeRequest.CompareAndSwap(nil, r) {
		return func() {}
	}
	w.session.callbackRequest.Store(r)
	return func() { w.session.activeRequest.Store(nil) }
}

// WriteHeader carries the callback request through a native header write.
func (w *sessionRequestWriter) WriteHeader(status int) {
	defer w.useRequest()()
	w.ResponseWriter.WriteHeader(status)
}

// Write carries the callback request through a native body write.
func (w *sessionRequestWriter) Write(b []byte) (int, error) {
	defer w.useRequest()()
	return w.ResponseWriter.Write(b)
}

// FlushError carries the callback request while flushing native writer buffers.
func (w *sessionRequestWriter) FlushError() error {
	defer w.useRequest()()
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// WriteHeader commits the session before a final response or protocol switch.
// Other informational responses pass through without committing session state.
func (w *sessionWriter) WriteHeader(status int) {
	if status >= 200 || status == 101 {
		if w.commit() != nil {
			return
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

// Write commits the session before forwarding body bytes. A failed commit returns
// its error without writing b.
func (w *sessionWriter) Write(b []byte) (int, error) {
	if err := w.commit(); err != nil {
		return 0, err
	}
	return w.ResponseWriter.Write(b)
}

// FlushError commits the session before flushing the underlying response writer.
// It returns commit failures or errors reported by http.ResponseController.
func (w *sessionWriter) FlushError() error {
	if err := w.commit(); err != nil {
		return err
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// UseSession attaches an authorized session to an API request and commits before
// its response. Call before writing; the caller owns credential authentication.
func (c *Context) UseSession(s *session.Session) error {
	if s == nil || c.session != nil || c.ResponseStarted() {
		return fmt.Errorf("cannot attach session to this request")
	}
	sw := &sessionWriter{ResponseWriter: c.writer.ResponseWriter, server: c.server, request: func() *http.Request { return c.Request }, session: s, contentEncoding: append([]string(nil), c.Response.Header().Values("Content-Encoding")...)}
	c.writer.ResponseWriter = sw
	c.session = s
	c.bindSessionWriter(sw)
	return nil
}
