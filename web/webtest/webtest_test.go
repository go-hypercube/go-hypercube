package webtest_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/apptest"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/webtest"
	"github.com/stretchr/testify/require"
)

// TestPrepareAndDo catches lifecycle bypass, request data loss, and automatic redirect following.
func TestPrepareAndDo(t *testing.T) {
	h := apptest.New(t, apptest.Options{})
	server := web.New(h.App)
	server.API("/api", func(r *web.Router) {
		r.Post("/echo", func(c *web.Context) error {
			require.Equal(t, "POST", c.Request.Method)
			require.Equal(t, "x=1", c.Request.URL.RawQuery)
			require.Equal(t, "application/json", c.Request.Header.Get("Content-Type"))
			var value map[string]string
			require.NoError(t, json.NewDecoder(c.Request.Body).Decode(&value))
			return c.JSON(http.StatusCreated, value)
		})
		r.Get("/redirect", func(c *web.Context) error { return c.Redirect(http.StatusSeeOther, "/api/echo") })
	})
	handler := webtest.Prepare(t.Context(), t, server)
	rr := webtest.Do(t, handler, webtest.JSONRequest(t, http.MethodPost, "/api/echo?x=1", map[string]string{"message": "hello"}))
	require.True(t, webtest.AssertStatus(t, rr, 201))
	require.True(t, webtest.AssertHeader(t, rr, "Content-Type", "application/json; charset=utf-8"))
	require.True(t, webtest.AssertJSON(t, rr, map[string]string{"message": "hello"}))
	redirect := webtest.Do(t, handler, httptest.NewRequest(http.MethodGet, "/api/redirect", nil))
	require.True(t, webtest.AssertStatus(t, redirect, 303))
	require.True(t, webtest.AssertHeader(t, redirect, "Location", "/api/echo"))
}

// TestCredentialHelpers catches headers shared between the input and derived requests.
func TestCredentialHelpers(t *testing.T) {
	base := httptest.NewRequest(http.MethodPost, "https://example.test/login", strings.NewReader("form"))
	base.Header["X-Multi"] = []string{"one", "two"}
	base.Header.Set("Cookie", "old=1")
	bearer := webtest.WithBearer(base, "secret")
	cookies := webtest.WithCookies(base, &http.Cookie{Name: "session", Value: "opaque"})
	csrf := webtest.WithCSRF(base, "csrf-token")
	require.Empty(t, base.Header.Get("Authorization"))
	require.Empty(t, base.Header.Get("X-CSRF-Token"))
	require.Equal(t, "Bearer secret", bearer.Header.Get("Authorization"))
	require.Equal(t, "csrf-token", csrf.Header.Get("X-CSRF-Token"))
	require.Len(t, cookies.Cookies(), 2)
	cookie, err := cookies.Cookie("session")
	require.NoError(t, err)
	require.Equal(t, "opaque", cookie.Value)
	for _, req := range []*http.Request{bearer, cookies, csrf} {
		req.Header["X-Multi"][0] = "changed"
	}
	require.Equal(t, "one", base.Header.Values("X-Multi")[0])
	require.True(t, base.Body == bearer.Body)
}

// TestDoPreservesContextAndBoundsWork catches replacement of request values or missing cooperative deadlines.
func TestDoPreservesContextAndBoundsWork(t *testing.T) {
	type key struct{}
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(context.WithValue(t.Context(), key{}, "value"))
	rr := webtest.Do(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "value", r.Context().Value(key{}))
		deadline, ok := r.Context().Deadline()
		require.True(t, ok)
		require.LessOrEqual(t, time.Until(deadline), 5*time.Second)
		_, err := io.WriteString(w, "ok")
		require.NoError(t, err)
	}), req)
	require.True(t, webtest.AssertBody(t, rr, "ok"))
	synctest.Test(t, func(t *testing.T) {
		fake := &testTB{TB: t, ctx: t.Context()}
		returned := false
		expectFatal(t, func() {
			webtest.Do(fake, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done(); returned = true }), httptest.NewRequest(http.MethodGet, "/", nil))
		})
		require.True(t, returned)
	})
}

// TestCanceledRequestsAndTests catches starting work after either owning context has ended.
func TestCanceledRequestsAndTests(t *testing.T) {
	for _, cancelTest := range []bool{false, true} {
		t.Run(map[bool]string{false: "request", true: "test"}[cancelTest], func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			fake := &testTB{TB: t, ctx: t.Context()}
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if cancelTest {
				fake.ctx = ctx
			} else {
				req = req.WithContext(ctx)
			}
			expectFatal(t, func() {
				webtest.Do(fake, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("canceled handler executed") }), req)
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		fake := &testTB{TB: t, ctx: ctx}
		expectFatal(t, func() {
			webtest.Do(fake, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { cancel(); <-r.Context().Done() }), httptest.NewRequest(http.MethodGet, "/", nil))
		})
	})
}

// TestAssertions catches false positives, malformed JSON, trailing values, and lossy large numbers.
func TestAssertions(t *testing.T) {
	good := httptest.NewRecorder()
	good.Header().Set("X-Test", "yes")
	good.WriteHeader(http.StatusAccepted)
	_, err := good.WriteString(`{"b":2,"a":1}`)
	require.NoError(t, err)
	require.True(t, webtest.AssertStatus(t, good, 202))
	require.True(t, webtest.AssertHeader(t, good, "x-test", "yes"))
	require.True(t, webtest.AssertBody(t, good, `{"b":2,"a":1}`))
	require.True(t, webtest.AssertJSON(t, good, json.RawMessage(`{ "a":1, "b":2 }`)))
	fake := &testTB{TB: t, ctx: t.Context()}
	require.False(t, webtest.AssertStatus(fake, good, 200))
	require.False(t, webtest.AssertHeader(fake, good, "X-Test", "no"))
	require.False(t, webtest.AssertBody(fake, good, "wrong"))
	require.False(t, webtest.AssertJSON(fake, good, map[string]int{"a": 2}))
	for _, body := range []string{`oops`, `{} {}`, `{"number":9007199254740993}`} {
		rr := httptest.NewRecorder()
		_, err := rr.WriteString(body)
		require.NoError(t, err)
		require.False(t, webtest.AssertJSON(fake, rr, json.RawMessage(`{"number":9007199254740992}`)))
	}
	require.False(t, webtest.AssertJSON(fake, good, make(chan int)))
	require.Equal(t, 8, fake.failures)
}

// TestInvalidInputsFailAtCallSite catches swallowed request encoding and preparation errors.
func TestInvalidInputsFailAtCallSite(t *testing.T) {
	fake := &testTB{TB: t, ctx: t.Context()}
	expectFatal(t, func() { webtest.JSONRequest(fake, http.MethodPost, "/", make(chan int)) })
	expectFatal(t, func() { webtest.JSONRequest(fake, "bad method", "/", nil) })
	expectFatal(t, func() { webtest.Prepare(t.Context(), fake, web.New(nil)) })
	req := webtest.JSONRequest(t, http.MethodPost, "/", nil)
	b, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, "null", string(b))
}

// testTB allows failures to be checked without marking the enclosing test failed.
type testTB struct {
	// TB supplies remaining methods from the owning test.
	testing.TB
	// ctx supplies independently controlled cancellation.
	ctx context.Context
	// failures counts nonfatal assertion failures.
	failures int
}

// Context supplies cancellation for the helper under test.
func (t *testTB) Context() context.Context { return t.ctx }

// Fatalf stops a helper at its call site.
func (*testTB) Fatalf(string, ...any) { panic("fatal") }

// Errorf counts nonfatal assertions.
func (t *testTB) Errorf(string, ...any) { t.failures++ }

// expectFatal verifies that a helper stops on invalid input or failed execution.
func expectFatal(t *testing.T, f func()) {
	t.Helper()
	defer func() { require.Equal(t, "fatal", recover()) }()
	f()
}

// TestAssertHeaderUsesCommittedHeaders catches assertions accepting headers a client never received.
func TestAssertHeaderUsesCommittedHeaders(t *testing.T) {
	rr := httptest.NewRecorder()
	rr.Header().Set("X-Test", "sent")
	rr.WriteHeader(http.StatusOK)
	rr.Header().Set("X-Test", "too late")
	require.True(t, webtest.AssertHeader(t, rr, "X-Test", "sent"))
}

// TestPrepareHonorsCancellation catches preparation that omits caller values or the helper deadline.
func TestPrepareHonorsCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := apptest.New(t, apptest.Options{})
		p := &waitingPlugin{}
		require.NoError(t, h.App.UsePlugin(p))
		fake := &testTB{TB: t, ctx: t.Context()}
		expectFatal(t, func() { webtest.Prepare(context.WithValue(t.Context(), prepareKey{}, "kept"), fake, web.New(h.App)) })
		require.Equal(t, "kept", p.value)
		require.Equal(t, 1, p.shutdowns)
	})
}

// prepareKey identifies a caller-owned preparation context value.
type (
	prepareKey struct{}
	// waitingPlugin forces preparation to reach its cooperative deadline.
	waitingPlugin struct {
		// value records the original caller context value.
		value any
		// shutdowns counts release of partially registered plugins.
		shutdowns int
	}
)

// Name identifies the waiting plugin.
func (*waitingPlugin) Name() string { return "waiting" }

// Version supplies a valid version.
func (*waitingPlugin) Version() string { return "v0.0.1" }

// Dependencies declares no prerequisites.
func (*waitingPlugin) Dependencies() []plugin.DependencyDesc { return nil }

// Register records caller values before waiting for cancellation.
func (p *waitingPlugin) Register(ctx context.Context, _ *plugin.App) (*plugin.Registration, error) {
	p.value = ctx.Value(prepareKey{})
	<-ctx.Done()
	return nil, ctx.Err()
}

// Boot is unreachable after registration times out.
func (*waitingPlugin) Boot(context.Context, *plugin.App) error { return nil }

// Shutdown records cleanup of partial registration.
func (p *waitingPlugin) Shutdown(context.Context, *plugin.App) error { p.shutdowns++; return nil }

// TestJSONRequestHasServerSemantics catches client requests changing HTTPS and relative-target behavior.
func TestJSONRequestHasServerSemantics(t *testing.T) {
	for _, target := range []string{"/path?value=one", "https://example.test/path?value=one"} {
		t.Run(target, func(t *testing.T) {
			request := webtest.JSONRequest(t, http.MethodPost, target, map[string]string{"message": "hello"})
			response := webtest.Do(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, target, r.RequestURI)
				require.Equal(t, "/path", r.URL.Path)
				require.Equal(t, "value=one", r.URL.RawQuery)
				if strings.HasPrefix(target, "https:") {
					require.NotNil(t, r.TLS)
					require.Equal(t, "example.test", r.Host)
				} else {
					require.Nil(t, r.TLS)
					require.Equal(t, "example.com", r.Host)
				}
				w.WriteHeader(http.StatusNoContent)
			}), request)
			require.True(t, webtest.AssertStatus(t, response, http.StatusNoContent))
		})
	}
}
