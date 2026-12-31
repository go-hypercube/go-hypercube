# Hypercube web

`web` is the first-party HTTP entry point. It uses the core application's services
and plugins; core applications do not need to import it. Project generation and
choosing database/cache drivers belong to the companion [CLI](https://github.com/go-hypercube/cli). The framework `console` package runs generated project commands.

```go
site := web.New(application, web.WithTemplates(templateFS), web.WithCSRFKey(persistentCSRFKey))
site.Web(routes.Web)
site.API("/api", routes.API)
return site.Run(ctx)
```

The generated bootstrap constructs the existing `app.App` with its selected
typed options, optional database/dialect, cache and queue, supplies an `fs.FS` containing `.html`
templates, and registers ordinary Go route functions. No global route registry,
manual middleware installation, or HTTP server goroutine is needed.

Run the complete SQL-free local example (no SQLite or CGO required):

```sh
go run ./examples/web
```

Visit http://127.0.0.1:8080/contact and /api/users/42. The example uses an ephemeral
CSRF key and memory cache/queue explicitly for local development. A
production bootstrap supplies its own persistent key and selected drivers.

## Routes and handlers

```go
func Web(r *web.Router) {
    r.Get("/users/{id}", users.Show).Name("users.show")
    r.Group("/admin", func(r *web.Router) {
        r.Get("/users", users.Index).Name("admin.users.index")
    }).Middleware(requireAdmin)
}

func (h *Users) Show(c *web.Context) error {
    user, err := h.service.Find(c.Request.Context(), c.Param("id"))
    if err != nil { return err }
    return c.JSON(http.StatusOK, user)
}
```

Use `Get`, `Post`, `Put`, `Patch`, `Delete`, `Head`, `Options`, or `Handle`.
Paths match exactly, including `/`. `{id}` matches one segment and `{path...}`
matches the remaining path, following Go ServeMux syntax. GET supports HEAD;
unmatched methods receive 405 with Allow. ServeMux's canonical path redirects
remain in effect. URL generation escapes each parameter and accepts a separate
`url.Values` for query parameters.

`Resource(path, name, ResourceHandlers{...})` registers index, create, store,
show, edit, update (PUT/PATCH), and destroy. `APIResource` omits create/edit.
Supply every corresponding handler. Resource parameters use `{id}`; names are
`name.index`, `name.show`, etc. The named update URL uses PUT. APIResource chooses
routes, not middleware: place it inside `API` for stateless behavior.

`Middleware` has type `func(web.Handler) web.Handler`. Registration order is
outermost first: global, outer groups, inner groups, route. Group middleware may
be chained after its callback. `FromHTTP` and `FromMiddleware` adapt native Go
handlers/middleware. `Context.Request` and `Context.Response` expose native
objects; use `http.NewResponseController` for flushing/hijacking through wrappers.
Hijacked connections remain the handler owner's responsibility.

`FromMiddleware` constructs each native wrapper once per handler chain. It renders
downstream errors and recovered panics through the active native writer before
the wrapper finishes; outer framework middleware receives nil for those errors.
Each callback has its own context and response status. Asynchronous middleware
must protect its response writer after returning, as `http.TimeoutHandler` does,
and callbacks must honor cancellation. Returning cancels the callback context and
prevents new callbacks from starting. Already-running callbacks retain upload
files and are included in `Run`'s bounded shutdown drain.

Plugins optionally implement `RegisterRoutes(*web.Router) error`. All plugins
boot before this hook runs, in dependency order. Hooks may register both Web and
API groups. Prefixes and names are explicit and globally unique. `Routes()` returns
detached metadata for CLI route listing. Configuration is frozen before serving;
late registration panics with `web.ErrFrozen`. Invalid or conflicting registrations
fail preparation. Registration callbacks should not start concurrent registration.

## Browser and API defaults

Web routes automatically receive cache-backed sessions and CSRF protection.
API routes receive neither and default to JSON error responses. API authentication
must be configured explicitly; applications using cookie authentication should
use Web routes so unsafe requests receive CSRF protection.

Handlers can return `web.Abort(status, message)`,
`web.AbortLocalized(status, i18n.Message{ID: "app.message"})`, or `*web.ValidationError`.
Unexpected errors and panics are logged and return generic 500 responses. Returning
an error after writing logs it without appending another response. Customize the
renderer with `Options.ErrorHandler`; write through the supplied context.

`Bind` accepts JSON, URL-encoded forms and multipart forms. Use `json`/`schema`
field tags and validator `validate` tags. Unknown fields are rejected; `_token`
and `_method` are excluded from form binding. `BindAndValidate` combines both.
`File` returns an uploaded file that the handler must close. Multipart temporary
files are removed after the request. Body limits apply to native handlers too.

API validation failures return 422 with `message` and `errors` fields; each
`errors[field]` is a list of `{code, message}` entries with stable rule codes and
localized text. Browser
failures flash field errors and redirect to a same-origin Referer, falling back
to `/`. `FlashInput("name", "email")` explicitly selects old form values; call it
before validation. Never select passwords or tokens. Browser forms may set
`_method` to PUT, PATCH or DELETE; CSRF is still required. API routes do not use
form method overrides.

`c.Session()` returns a request-scoped session or `ErrSessionUnavailable`. Session
methods include Get, Put, Delete, Renew, Invalidate, Flash and Flashed. Mutate the
session before writing or flushing. Renew the token on privilege changes. Keys and values are strings. `Get(key)` returns `(string, bool)`. Structured
application values can be explicitly encoded as JSON strings.
Flash values survive the redirect and are removed at the next browser request.
Cache errors fail the response instead of silently discarding session changes.
Concurrent writes to the same session use last-write-wins semantics; the portable
cache contract does not provide per-session locking. Use a shared cache across
replicas and a separate session.Options.Namespace for each application.

Views use `html/template` with its escaping, `define`/`template` layouts and
partials. Files are parsed once at startup. `c.View(name, data)` renders before
writing, so template errors do not produce partial pages. Helpers are:

- `{{route "users.show" "id" "42"}}`
- `{{csrfField}}` and `{{csrfToken}}`
- `{{flash "notice"}}`, `{{old "email"}}`, `{{fieldErrors "email"}}`
- `{{t .Message}}`, `{{locale}}`, and `{{dir}}` for catalog descriptors and request language.

See [localization](../i18n/README.md) for application catalog overrides,
`Context.T`/`Context.Locale`, and `Options.LocaleResolver`. Browser validation
messages are translated after redirects, using the destination request's locale.

CSRF tokens are accepted from `_token` or `X-CSRF-Token`. CSRF rejection returns
403. CORS is available as opt-in middleware. The optional [hypercube-auth plugin](https://github.com/go-hypercube/hypercube-auth/blob/main/README.md) provides authentication. Database
model binding, a template compiler, and a project generator are not included.

## Configuration and ownership

`DefaultOptions()` provides defaults; explicit typed options override
those values. Malformed configuration is an error. `WithOptions` replaces the
whole configuration, so start with `DefaultOptions()`. `WithAddress`,
`WithTemplates`, `WithCSRFKey` and `WithDevelopment` override individual settings.

| Setting | Default |
| --- | --- |
| Address | `:8080` |
| ReadHeaderTimeout | `5s` |
| ReadTimeout / WriteTimeout | `30s` |
| IdleTimeout | `60s` |
| ShutdownTimeout | `30s` |
| MaxBodyBytes | `1048576` |
| Development | `false` |
| CSRFKey | Required for Web routes: 32 raw random bytes supplied through WithCSRFKey or Options.CSRFKey |
| session.Options.Lifetime | `2h` |
| session.Options.Timeout | `5s` |
| session.Options.Namespace | `hypercube:session:` |
| SessionCookie | `hypercube_session` |

Cookies are HttpOnly, SameSite=Lax, host-only, path `/`, and Secure unless explicit
local HTTP development is enabled. TLS termination and trusted proxy/origin
configuration belong to deployment; forwarded headers are not trusted implicitly.
The default write timeout suits ordinary pages/APIs; configure it appropriately
for long responses. Session operations and request work honor context cancellation.

`Run(ctx)` owns setup, boot, route collection, validation, listening and shutdown.
Cancellation drains HTTP before plugin cleanup. It force-closes connections at
the drain deadline, then gives canceled handlers one further shutdown budget to
return before plugin cleanup. If handlers still run, Run returns
`ErrHandlersRunning` and leaves application cleanup to the caller after those
handlers finish. Handlers must honor request cancellation; Go cannot forcibly
stop handler code. Normal cancellation returns
nil when cleanup succeeds. Startup or serving failures are returned. A Server is
single-use, including failed preparation; build a new instance to retry.

`Handler(ctx)` performs the same preparation and returns an `http.Handler` for
embedding or tests. On success its caller owns draining the external server and
calling `application.Shutdown` with a fresh context. Preparation failures clean
up automatically. Injected resources, externally started workers and schedulers
remain caller-owned; coordinate them before releasing plugin dependencies.
When embedding asynchronous native middleware, the external owner must also join
its callbacks before application shutdown, even if the HTTP response has finished.

## Selecting a JSON codec

Each server defaults to `encoding/json`. Use `WithJSONCodec` to select a backend
for JSON request binding, response helpers, and framework JSON error responses:

```go
import "github.com/go-hypercube/go-hypercube/web/codec/json/gojson"

site := web.New(application, web.WithJSONCodec(gojson.New()))
```

Sonic uses its standard-library-compatible configuration. Its constructor returns
an error on unsupported targets instead of silently selecting another backend:

```go
import "github.com/go-hypercube/go-hypercube/web/codec/json/sonic"

codec, err := sonic.New()
if err != nil {
    return err
}
site := web.New(application, web.WithJSONCodec(codec))
```

The pinned Sonic adapter supports Go 1.27 on AMD64/ARM64 Linux, macOS, and Windows.
Other targets, including future Go versions outside its verified support window,
return `sonic.ErrUnsupported`. The default `web` dependency tree does not import
either alternative JSON backend. Adapter packages live in the same Go module.

Custom codecs implement `web/codec/json.Codec`. They must be safe for concurrent
requests and return independent encoders/decoders. There is no global codec
selection; different servers may use different implementations. Nil codecs are
rejected during preparation. `DefaultOptions()` includes the standard-library codec.
The existing strict binding and body-limit rules apply to every backend.

## Response renderers

`Context.Render(status, renderer)` handles response status and session commits.
The independent `web/render` package provides these representations:

| Helpers | Representation |
| --- | --- |
| `JSON`, `IndentedJSON` | JSON, optionally with four-space indentation |
| `PureJSON` | JSON with HTML escaping disabled; do not embed it in HTML |
| `ASCIIJSON` | JSON with non-ASCII characters escaped, including surrogate pairs |
| `JSONP(status, callback, value)` | JSON in an explicit identifier or dotted callback path |
| `HTML`, `View`, `Text` | Prepared HTML, escaped templates, or plain text |
| `XML`, `YAML`, `TOML` | Values using `xml`, `yaml`, or `toml` field tags |
| `Protobuf` | A generated `proto.Message` |
| `MsgPack`, `BSON` | Values using `codec` or `bson` field tags |
| `Data(status, contentType, bytes)` | Prepared bytes with a chosen media type |
| `PDF(status, bytes)` | Existing PDF bytes; no document generation |
| `DataFromReader` | A synchronous streaming response |

The ordinary format helpers take `(status, value)` and return an error. Request
binding still accepts JSON and forms; these output formats do not add input decoders
or automatic content negotiation. JSON responses retain their trailing newline.
Invalid JSONP callbacks return an error before writing any JavaScript.

Finite renderers finish encoding before the first write. Encoding or template
errors can therefore become normal error responses instead of partial success
responses. HEAD and statuses that prohibit a body send headers without encoding
or consuming the payload. Errors after writing starts are logged without appending
another response. If the selected JSON codec cannot even encode an error payload,
the server sends a minimal plain-text 500 response when still unwritten.

Context helpers supply their server's JSON codec. When using a JSON renderer
directly, supply its codec explicitly:

```go
return c.Render(http.StatusOK, render.JSON{
    Data: users,
    Codec: jsoncodec.Stdlib{},
})
```

To add a representation, implement `render.Renderer`:

```go
type Renderer interface {
    WriteHeaders(http.Header)
    Render(io.Writer) error
}
```

`WriteHeaders` sets metadata without consuming data; it is also called for HEAD.
Explicit content types are preserved by built-in renderers. Buffer custom encodings
before writing if encoding errors should leave the response unwritten.

`DataFromReader(status, contentLength, contentType, reader, headers)` copies bytes
through the active response and session writers without starting a goroutine or
closing the reader. The caller owns closing it and arranging cancellation of
blocking reads through `c.Request.Context()`. A length of `-1` omits Content-Length;
use it when middleware changes the payload size. HEAD writes the known length
and other headers without reading. Extra headers are copied without modifying the
caller's map.

```go
file, err := os.Open("report.pdf")
if err != nil {
    return err
}
defer file.Close()
info, err := file.Stat()
if err != nil {
    return err
}
return c.DataFromReader(http.StatusOK, info.Size(), "application/pdf", file,
    map[string]string{"Content-Disposition": `attachment; filename="report.pdf"`})
```

## Common middleware

`web/middleware` provides opt-in helpers using the same `web.Middleware` type as
application middleware. Nothing in this package is installed automatically.

There are two registration stages:

- `site.BeforeRouting(...)` runs before form parsing and route matching, outside
  browser sessions and CSRF. Use it for CORS, request IDs, trusted proxy resolution,
  path rewriting, and early request restrictions. Recovery, access logging, body
  limits, and request cleanup still surround this stage.
- `site.Middleware(...)`, group middleware, and route middleware keep their existing
  behavior after route matching. On browser routes, these handlers can use sessions.

Both stages run their first registered middleware outermost and freeze at preparation.
Early errors use API-prefix JSON/browser HTML defaults. Early responses, including
CORS preflights, receive normal logging and cleanup. Rewritten requests preserve the
original client URL for access logging.

```go
import (
    "github.com/go-hypercube/go-hypercube/web/middleware"
    "github.com/rs/cors"
)

proxy, err := middleware.RealIP(middleware.RealIPOptions{
    TrustedProxies: []string{"192.0.2.0/24"}, // Replace with your connecting proxy ranges.
})
if err != nil {
    return err
}
site.BeforeRouting(
    middleware.RequestID(),
    proxy,
    middleware.CORS(cors.Options{
        AllowedOrigins: []string{"https://app.example.com"},
        AllowedMethods: []string{"GET", "POST", "PUT", "DELETE"},
        AllowCredentials: true,
    }),
    middleware.StripSlashes(),
)
```

`RequestID()` accepts a valid UUID from `X-Request-ID` or generates one. It returns
the ID in the response header and exposes it as `c.RequestID()`. IDs are for
correlation. `c.Logger()` and the built-in access, panic, and error logs include
the shared request ID and client IP. Request headers are not logged wholesale.

`c.ClientIP()` initially returns the socket peer. `RealIP` trusts no proxy headers
unless the connecting peer matches `TrustedProxies`. It tries `IPHeaders` in order,
defaulting to `X-Forwarded-For` then `X-Real-IP`. Forwarded chains are walked from
nearest to farthest until the first untrusted address. Malformed values fall back
to the socket peer. Full IPv6 addresses and the original `Request.RemoteAddr` are
preserved; IP metadata is shared safely across native request clones.

| Helper | Behavior |
| --- | --- |
| `SetHeader(key, value)` | Set a response header before the next handler |
| `AllowContentType(types...)` | Reject disallowed media types with 415, ignoring parameters/case |
| `NoCache()` | Set response cache-prevention headers without removing request preconditions |
| `Maybe(middleware, predicate)` | Select per request while constructing the wrapped handler only once |
| `If(enabled, middleware)` | Select at configuration time; disabled middleware is not constructed |
| `WithValue(key, value)` | Add a context value using a private comparable key |
| `PathRewrite(oldPrefix, newPrefix)` | Rewrite a literal path prefix before matching, preserving escaped suffixes and query |
| `StripSlashes()` | Internally strip trailing literal slashes while preserving `/` |
| `Timeout(duration)` | Apply a cooperative request deadline |
| `Throttle(options)` | Bound active request lifetimes and an optional waiting backlog |
| `Sunset(options)` | Advertise independent deprecation and sunset dates |

`AllowContentType` does not read the body. Known-empty bodies bypass the check;
unknown-length or chunked bodies require an allowed Content-Type. Mount it before
routing to reject form types before form parsing. It does not replace `Bind` or
the server's body limit.

`PathRewrite` matches literal segment boundaries rather than arbitrary substrings.
Prefixes are decoded absolute paths; an empty replacement removes the old prefix.
Rewriting and slash stripping clone requests instead of modifying the caller's URL.

`Timeout` creates no background handler goroutine. Work must honor
`c.Request.Context()`. When the handler returns after the deadline, an unwritten
response becomes 504. If a response already started, its contents remain intact
and the deadline failure is logged. It cannot forcibly stop uncooperative code.

```go
deadline, err := middleware.Timeout(5 * time.Second)
if err != nil {
    return err
}
limit, err := middleware.Throttle(middleware.ThrottleOptions{
    Limit: 32,
    BacklogLimit: 16,
    BacklogTimeout: time.Second,
    RetryAfter: time.Second,
})
if err != nil {
    return err
}
site.BeforeRouting(deadline, limit)
```

`Throttle` is concurrency control, not a rate limiter. A zero backlog rejects
immediately when active capacity is full. A nonzero backlog needs a positive
timeout. Excess or expired queue capacity returns 503, optionally with Retry-After
rounded up to seconds. Canceled waiting requests do not start handlers. Capacity
remains held until the request and admitted native callbacks finish, including
after a native timeout response has already returned. Reusing one middleware
instance shares its budget across every route where it is mounted.

`SunsetOptions.DeprecatedAt` produces an RFC 9745 structured date such as
`Deprecation: @1688169599`. `SunsetAt` produces an RFC 8594 HTTP date in GMT.
Supply at least one date; sunset cannot precede deprecation. `Links` accepts
preformatted Link header values. These headers do not disable the route.

Constructors with configuration validation (`AllowContentType`, `RealIP`,
`Timeout`, `Throttle`, `PathRewrite`, and `Sunset`) return errors wrapping
`middleware.ErrInvalidOptions`. Their options are validated before serving.

Heartbeat can be a regular stateless route:

```go
site.API("", func(r *web.Router) {
    r.Get("/ping", func(c *web.Context) error {
        return c.Text(http.StatusOK, "pong")
    })
})
```

Recovery, access logging, body limits, and browser CSRF remain built in. Application
localization belongs in application middleware or a plugin; no rate limiter is
included in this middleware package.

## Shared sessions and API data

The default browser provider is `application.Sessions()`. Configure it through
`app.Options.Sessions`, or override browser storage with
`web.WithSessionProvider(provider)`. `session.Options.Lifetime`, `session.Options.Timeout`
and `session.Options.Namespace` configure the application's default cache provider;
`SessionCookie` remains a web setting. Session options formerly in `web.Options`
now belong to `session.Options`.

API routes remain stateless until middleware is installed. For provider-issued
credentials use `web.BearerSessions(provider)`; for first-party auth access tokens
use `auth.RequireAuth(auth.BearerGuard)`. Both expose string data through
`c.Session()`, commit changes before writing, and never issue cookies on API routes.

To issue a general API credential, create a session, put values, call
`Save(ctx)`, and return its token explicitly. After `Renew(ctx)` or changing a
deadline, call `Save(ctx)` and return the replacement token to the client.
`web.Context.UseSession` is the integration point for trusted authentication
middleware and requires an already-authorized session.

See [session configuration and examples](../session/README.md).

`web.BearerSessions(provider)` returns `(web.Middleware, error)`. Check the setup error before installing the middleware; nil or invalid providers are rejected. Browser routes require a valid explicit web or application session provider. Stateless API routes need neither cache nor sessions.

## Health probes

Call `site.Health("/health", nil)` for stateless liveness and readiness routes.
Supply an authentication-and-authorization callback to register diagnostics.
See [application health](../health/README.md) for dependency checks, timeout
budgets, middleware scoping, and embedded-server draining.

## Explicit API resources

Use [resource projection](../resource/README.md) to select response DTO fields
before calling `c.JSON`. `resource.One`, `resource.Many`, and `resource.Paginated`
return ordinary envelopes encoded by the server's selected JSON codec. Finish
mapping before writing so projection errors reach the existing error handler.
`Router.APIResource` registers routes and does not control serialization.
See [the standalone data helper example](../examples/data-helpers/README.md).

## Route preparation extensions

`Server.AfterRoutes(func(context.Context, []*web.Route) error)` runs synchronous
callbacks after application and plugin routes are collected, frozen and validated.
Callbacks run once, in registration order, before the handler is published or a
listener is opened. Each callback receives its own slice of frozen route handles;
`Route.Info()` returns detached metadata. Honor the preparation context and return
errors to fail startup with normal application cleanup. Nil callbacks are invalid.
Late configuration continues to panic with `ErrFrozen`.

`Router.Stateless` creates an API-mode scope without claiming an API fallback
namespace. It suits isolated document or diagnostic endpoints; parent/scope
middleware still applies and unrelated unmatched browser requests remain HTML.

The optional `hypercube-openapi` companion provides typed handlers and OpenAPI
3.1 documents using these hooks. Its pinned compatibility job runs in the main
Go test workflow, using the same approval policy and final CI check as the other
integration jobs.

### Application master keys

Use `config.AppKeys(values)`, derive the `csrf` purpose and pass the set with
`web.WithCSRFKeys(keys)`. Retained-key cookies are authenticated with Gorilla
securecookie and re-signed under the current key without changing the underlying
CSRF token. Existing forms keep working; normal request-token and origin checks
still apply. Old keys must remain through the cookie lifetime (12 hours after the
last old-key writer stops). `WithCSRFKey` remains available for explicit low-level
injection and clears any previously selected rotating set.
