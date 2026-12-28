# HTTP tests

Create an application with `apptest.New`, register routes on `web.New(h.App)`, and
call `webtest.Prepare(t.Context(), t, server)`. Preparation calls the existing
`Server.Handler`, including Setup and Boot. The harness owns application cleanup.

`JSONRequest(t, method, target, value)` uses `encoding/json` and sets JSON content
type and Accept headers. Requests use `httptest` server semantics, including TLS
for HTTPS targets and an `example.com` host for relative targets. Pass `json.RawMessage` for pre-encoded JSON. A nil value
encodes `null`. `Do(t, handler, request)` executes synchronously and returns an
`httptest.ResponseRecorder`; redirects stay visible and are never followed.

`WithBearer(request, token)`, `WithCookies(request, cookies...)`, and
`WithCSRF(request, token)` return request copies with independent headers. They
send real credentials through the normal middleware. Obtain cookies and a CSRF
token from an initial browser response, then pass both on the next request.
Supply a same-origin Origin or Referer for HTTPS browser requests. Bodies and
context remain shared, so constructing a copy does not rewind a consumed body.

Preparation and execution preserve caller context values, observe request and
test cancellation, and add a five-second budget. Hooks and handlers must honor
cancellation: these helpers do not launch or abandon background handler goroutines.
Invalid request construction, preparation, and canceled execution fail at the
calling test via `Fatalf`.

`AssertStatus`, `AssertHeader`, `AssertBody`, and `AssertJSON` report nonfatal
failures and return booleans. Headers reflect the committed response and use
case-insensitive lookup; body comparisons are exact and do not consume the body.
JSON assertions accept an ordinary Go value or `json.RawMessage`, ignore object
key order and whitespace, and preserve array order and exact number spelling.
Malformed documents, trailing JSON values, and unencodable expectations fail.

See the runnable [HTTP example](../../examples/testing/testing_test.go). The auth
companion's `TestTestingHelpersRealCredentialsParallel` demonstrates real bearer
login, browser cookies, CSRF, logout, and isolation with SQLite and its existing
notification fixtures.
