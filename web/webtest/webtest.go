// Package webtest provides synchronous net/http helpers for framework HTTP tests.
package webtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/web"
)

// defaultTimeout bounds cooperative handler preparation and request execution.
const defaultTimeout = 5 * time.Second

// Prepare calls server.Handler synchronously with a five-second budget and test
// cancellation. The caller owns application cleanup, usually through apptest.
// Plugin hooks must honor their context; framework failure cleanup has its own budget.
func Prepare(ctx context.Context, tb testing.TB, server *web.Server) http.Handler {
	tb.Helper()
	ctx, cancel := operationContext(ctx, tb.Context())
	defer cancel()
	handler, err := server.Handler(ctx)
	if err != nil {
		tb.Fatalf("prepare HTTP handler: %v", err)
		return nil
	}
	if err := ctx.Err(); err != nil {
		tb.Fatalf("prepare HTTP handler: %v", err)
		return nil
	}
	return handler
}

// Do executes handler synchronously and returns its recorded response without
// following redirects. The request keeps context values and gains test cancellation
// and a five-second deadline. Handlers must honor cancellation; Do never abandons
// an active handler in a background goroutine. A canceled operation fails the test.
func Do(tb testing.TB, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	tb.Helper()
	ctx, cancel := operationContext(request.Context(), tb.Context())
	defer cancel()
	if err := ctx.Err(); err != nil {
		tb.Fatalf("execute HTTP request: %v", err)
		return nil
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request.WithContext(ctx))
	if err := ctx.Err(); err != nil {
		tb.Fatalf("execute HTTP request: %v", err)
		return nil
	}
	return response
}

// JSONRequest encodes value with encoding/json and builds a request with the
// supplied method and target, inbound server fields, an application/json content
// type, and JSON Accept. HTTPS targets include TLS; relative targets use example.com.
// Pass json.RawMessage for pre-encoded JSON; nil encodes JSON null.
func JSONRequest(tb testing.TB, method, target string, value any) (request *http.Request) {
	tb.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		tb.Fatalf("encode JSON request: %v", err)
		return nil
	}
	// httptest constructs the inbound fields (including TLS for HTTPS) that a
	// real HTTP server supplies. Convert its invalid-input panic to a test failure.
	defer func() {
		if failure := recover(); failure != nil {
			tb.Fatalf("construct JSON request: %v", failure)
			request = nil
		}
	}()
	request = httptest.NewRequest(method, target, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	return request
}

// WithBearer returns a shallow request copy with independently copied headers
// and a real Bearer Authorization credential. The body and context are shared.
func WithBearer(request *http.Request, token string) *http.Request {
	out := copyHeaders(request)
	out.Header.Set("Authorization", "Bearer "+token)
	return out
}

// WithCookies returns a request with independent headers and the added cookies.
// Existing cookies are preserved; the body and context are shared with request.
func WithCookies(request *http.Request, cookies ...*http.Cookie) *http.Request {
	out := copyHeaders(request)
	for _, cookie := range cookies {
		out.AddCookie(cookie)
	}
	return out
}

// WithCSRF returns a request with independent headers and an X-CSRF-Token header.
// Supply the real token and cookie from a browser response through normal middleware.
// HTTPS callers must also supply the usual same-origin Origin or Referer header.
func WithCSRF(request *http.Request, token string) *http.Request {
	out := copyHeaders(request)
	out.Header.Set("X-CSRF-Token", token)
	return out
}

// copyHeaders preserves the request while detaching all header slices.
func copyHeaders(request *http.Request) *http.Request {
	out := new(http.Request)
	*out = *request
	out.Header = request.Header.Clone()
	if out.Header == nil {
		out.Header = make(http.Header)
	}
	return out
}

// operationContext retains caller values and bounds work by both lifetimes.
func operationContext(parent, test context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, defaultTimeout)
	stop := context.AfterFunc(test, cancel)
	if test.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}

// assertionT permits ordinary test reporters and assertion spies.
type assertionT interface {
	// Helper marks assertion helper frames.
	Helper()
	// Errorf reports a nonfatal assertion failure.
	Errorf(string, ...any)
}

// AssertStatus checks the recorded status code and reports a nonfatal failure.
func AssertStatus(tb assertionT, response *httptest.ResponseRecorder, want int) bool {
	tb.Helper()
	if response.Code != want {
		tb.Errorf("HTTP status = %d, want %d; body: %s", response.Code, want, response.Body.String())
		return false
	}
	return true
}

// AssertHeader checks committed response headers using case-insensitive lookup.
// An empty expected value also matches an absent header.
func AssertHeader(tb assertionT, response *httptest.ResponseRecorder, key, want string) bool {
	tb.Helper()
	if got := response.Result().Header.Get(key); got != want {
		tb.Errorf("HTTP header %q = %q, want %q", key, got, want)
		return false
	}
	return true
}

// AssertBody checks the exact response body without consuming it.
func AssertBody(tb assertionT, response *httptest.ResponseRecorder, want string) bool {
	tb.Helper()
	if got := response.Body.String(); got != want {
		tb.Errorf("HTTP body = %q, want %q", got, want)
		return false
	}
	return true
}

// AssertJSON compares response JSON to the JSON encoding of want, ignoring object
// key order and whitespace. Array order and number spelling are significant;
// numbers are never converted to floats. Use json.RawMessage for pre-encoded JSON.
// Malformed JSON, trailing values, and values that cannot be encoded fail the assertion.
func AssertJSON(tb assertionT, response *httptest.ResponseRecorder, want any) bool {
	tb.Helper()
	expected, err := json.Marshal(want)
	if err != nil {
		tb.Errorf("encode expected JSON: %v", err)
		return false
	}
	actualValue, err := decodeJSON(response.Body.Bytes())
	if err != nil {
		tb.Errorf("decode response JSON: %v; body: %s", err, response.Body.String())
		return false
	}
	expectedValue, err := decodeJSON(expected)
	if err != nil {
		tb.Errorf("decode expected JSON: %v", err)
		return false
	}
	if !reflect.DeepEqual(actualValue, expectedValue) {
		tb.Errorf("HTTP JSON = %s, want %s", response.Body.String(), expected)
		return false
	}
	return true
}

// decodeJSON validates a single document while retaining exact JSON numbers.
func decodeJSON(data []byte) (any, error) {
	if !json.Valid(data) {
		return nil, fmt.Errorf("invalid JSON document")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode JSON: %w", err)
	}
	return value, nil
}
