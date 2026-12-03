package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/go-hypercube/go-hypercube/cache"
)

// cacheStore adapts the application cache to SCS with namespaced keys and a
// timeout for every operation. It does not own the cache's lifecycle.
type cacheStore struct {
	cache   cache.Cache
	prefix  string
	timeout time.Duration
}

var _ scs.CtxStore = (*cacheStore)(nil)

// Delete removes token using a background context bounded by the store timeout.
func (s *cacheStore) Delete(token string) error { return s.DeleteCtx(context.Background(), token) }

// Find looks up token using a background context bounded by the store timeout.
func (s *cacheStore) Find(token string) ([]byte, bool, error) {
	return s.FindCtx(context.Background(), token)
}

// Commit saves session bytes until expiry using a background context bounded by
// the store timeout. An expired deadline removes the session instead.
func (s *cacheStore) Commit(token string, b []byte, expiry time.Time) error {
	return s.CommitCtx(context.Background(), token, b, expiry)
}

// DeleteCtx removes the namespaced session key, honoring ctx and the store timeout.
func (s *cacheStore) DeleteCtx(ctx context.Context, token string) error {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.cache.Delete(ctx, s.prefix+token)
}

// FindCtx loads session bytes, honoring ctx and the store timeout. A missing
// cache key returns nil, false, nil; other cache errors are returned to the caller.
func (s *cacheStore) FindCtx(ctx context.Context, token string) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	v, err := s.cache.Get(ctx, s.prefix+token)
	if errors.Is(err, cache.ErrNotFound) {
		return nil, false, nil
	}
	return []byte(v), err == nil, err
}

// CommitCtx saves session bytes with a TTL derived from expiry, honoring ctx and
// the store timeout. Deadlines at or before the current time delete the key.
func (s *cacheStore) CommitCtx(ctx context.Context, token string, b []byte, expiry time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	ttl := time.Until(expiry)
	if ttl <= 0 {
		return s.cache.Delete(ctx, s.prefix+token)
	}
	return s.cache.Set(ctx, s.prefix+token, string(b), ttl)
}

// ErrSessionUnavailable is returned when a context has no browser session,
// including on stateless API routes.
var ErrSessionUnavailable = errors.New("session unavailable on stateless route")

type sessionContextKey struct{}

// Session is request scoped. Update it before writing the response. Values must
// be supported by SCS's gob codec; register custom concrete types with encoding/gob.
type Session struct {
	manager *scs.SessionManager
	ctx     context.Context
	flash   map[string]any
}

// Get returns the value stored under key, or nil when the key is absent.
func (s *Session) Get(key string) any { return s.manager.Get(s.ctx, key) }

// Put stores value under key for persistence before the response is written.
// Values must be supported by the session's gob codec.
func (s *Session) Put(key string, value any) { s.manager.Put(s.ctx, key, value) }

// Delete removes key from the session before the response is written.
func (s *Session) Delete(key string) { s.manager.Remove(s.ctx, key) }

// Renew rotates the session token while preserving its data and deleting the old
// token from the store. Call it before writing, for example after a privilege change.
// Pass the active Request.Context() so store operations honor handler cancellation.
func (s *Session) Renew(ctx context.Context) error {
	return s.manager.RenewToken(sessionOperationContext{Context: ctx, state: s.ctx})
}

// Invalidate destroys the session data and token. Call it before writing so the
// response can expire the browser's session cookie.
// Pass the active Request.Context() so store operations honor handler cancellation.
func (s *Session) Invalidate(ctx context.Context) error {
	return s.manager.Destroy(sessionOperationContext{Context: ctx, state: s.ctx})
}

// sessionOperationContext preserves private SCS values while using the caller's
// cancellation, deadline, and current request values for store operations.
type sessionOperationContext struct {
	// Context supplies the active handler's cancellation and deadline.
	context.Context
	// state retains the loaded session independently of the request context.
	state context.Context
}

// Value prefers active request values, falling back to the private session state.
func (c sessionOperationContext) Value(key any) any {
	if value := c.Context.Value(key); value != nil {
		return value
	}
	return c.state.Value(key)
}

// SetDeadline changes the absolute session expiry before the response is written.
func (s *Session) SetDeadline(expire time.Time) { s.manager.SetDeadline(s.ctx, expire) }

// Flash stores a value for the next browser request, where it is available through
// Flashed. Call it before writing; the value must be supported by the gob codec.
func (s *Session) Flash(key string, value any) {
	values, _ := s.manager.Get(s.ctx, "_hypercube_flash").(map[string]any)
	if values == nil {
		values = map[string]any{}
	}
	values[key] = value
	s.manager.Put(s.ctx, "_hypercube_flash", values)
}

// Flashed returns a flash value received from the previous browser request, or
// nil if absent. Repeated reads within this request return the same value.
func (s *Session) Flashed(key string) any { return s.flash[key] }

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
		ctx, err := s.sessions.Load(r.Context(), token)
		if err != nil {
			s.render(s.newContext(w, r, false), err)
			return
		}
		// Keep SCS's internal context on the session, not on the request.
		// This isolates managers initialized without SCS's private context key,
		// including when a native handler dispatches to another web Server.
		flashed, _ := s.sessions.Pop(ctx, "_hypercube_flash").(map[string]any)
		session := &Session{manager: s.sessions, ctx: ctx, flash: flashed}
		r = r.WithContext(context.WithValue(r.Context(), sessionContextKey{}, session))
		sw := &sessionWriter{
			ResponseWriter: w, server: s, request: func() *http.Request { return r }, session: session,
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
	manager := w.server.sessions
	r := w.activeRequest.Load()
	if r == nil {
		r = w.callbackRequest.Load()
	}
	if r == nil {
		r = w.request()
	}
	ctx := sessionOperationContext{Context: r.Context(), state: w.session.ctx}
	switch manager.Status(ctx) {
	case scs.Modified:
		var token string
		var expiry time.Time
		token, expiry, w.err = manager.Commit(ctx)
		if w.err == nil {
			manager.WriteSessionCookie(ctx, w.ResponseWriter, token, expiry)
		}
	case scs.Destroyed:
		manager.WriteSessionCookie(ctx, w.ResponseWriter, "", time.Time{})
	}
	if w.err != nil {
		// Inner transforming writers are bypassed, but outer writers still encode
		// this error. Restore the encoding from before the inner middleware ran.
		header := w.Header()
		header.Del("Content-Encoding")
		for _, encoding := range w.contentEncoding {
			header.Add("Content-Encoding", encoding)
		}
		w.server.render(w.server.newContext(w.ResponseWriter, r, false), fmt.Errorf("save session: %w", w.err))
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
