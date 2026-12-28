# Application health

Select dependency checks explicitly in app.Options.Health.Checks. An empty list
supports SQL-free, cache-free, queue-free apps. Liveness never calls dependencies;
readiness requires Boot to complete and closes permanently when draining starts.

Use health.SQL("database", db) or health.Cache("cache", store) to construct a
required check. Check constructor errors before passing the result to app.New.
SQL uses PingContext. Cache performs Has on __hypercube_health__; a missing key
succeeds. It tests reads and connectivity, not writes. Set Optional to true for a
failed check to report degraded while remaining ready. Custom checks use
health.Check{Name: "broker", Run: client.Ping} with a context-aware callback.
Checks never own dependencies.

Defaults are a two-second overall budget and 500 milliseconds per check. Zero
selects defaults; negative budgets fail construction. Checks run serially in
registration order; remaining checks are skipped if the overall context ends.
Callbacks must honor cancellation and be concurrency safe. Deadlines are
cooperative: callbacks ignoring context cannot be forcibly stopped. There is no
polling, caching, or retrying.

Call site.Health("/health", nil) to register GET and HEAD /health/live and
/health/ready. Public responses contain only aggregate status. Healthy and
degraded return 200; unavailable returns 503. All responses use no-store.

To enable /health/details, instead supply a func(*web.Context) error callback
that authenticates the caller and requires an operations permission. Register
Health once per prefix. The callback must not write a response and receives a
two-second cooperative budget, capped by the incoming request deadline. Explicit
401/403 web.HTTPError denials preserve their status; other errors return 403,
panics return 500, and authorization cancellation/deadlines return 503. Denials
run no checks. Authorized diagnostics then use the configured readiness budgets.

Details contain nonsecret check names, statuses, durations in milliseconds, and
fixed codes: ok, error, timeout, canceled, panic, skipped. Raw errors, panic
values, credentials, and stack traces are never returned. Use nonsecret labels.
Global and BeforeRouting middleware still apply; keep dependency-using
session/authentication policy scoped to business routes. Health routes themselves
require neither a session provider nor a CSRF key. Query strings cannot enable
details.

Server.Run marks the app unready before stopping admission, joins admitted
requests including probes, then cleans up plugins. New requests are rejected
during drain and the listener closes; continued HTTP liveness access during
shutdown is not guaranteed. Startup binds only after preparation, so probes see
connection refusal until startup completes.

For embedded Server.Handler, call application.MarkUnready(), stop admission,
drain/join requests and native callbacks, call application.Shutdown(ctx), then
release caller-owned dependencies. Programmatic probe callers also own
cancellation/joining their calls before resources are released. MarkUnready is
idempotent and irreversible. Terminal startup failure and completed shutdown
make both liveness and readiness unavailable.
