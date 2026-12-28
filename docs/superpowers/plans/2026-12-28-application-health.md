# Application Liveness and Readiness Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give operators separate process liveness, dependency readiness, and authenticated diagnostics, with explicit dependency selection and bounded check contexts.

**Architecture:** Add an immutable, HTTP-independent `health` runner; let `app.App` combine its reports with the existing lifecycle state. Add opt-in stateless web routes and mark the application unready before HTTP draining, preserving the current drain-before-plugin-cleanup order.

**Tech Stack:** Existing Go module (`go 1.27.3`), standard-library contexts and `database/sql`, existing cache contract, `testify/require`, `go-sqlmock`, and `testing/synctest`. No new dependencies or driver changes.

**Spec:** [Issue #48: Application liveness and readiness checks](https://github.com/go-hypercube/go-hypercube/issues/48). The issue has no comments or prescribed API, paths, budgets, or degradation policy; those are proposed decisions below.

## Global Constraints

- Follow `AGENTS.md`: document every function, struct and field, interface and method, and global variable; use `any` and sentinel errors when error identity matters.
- Every goroutine has an owner and shutdown mechanism. Checks run synchronously and must honor their supplied contexts; do not start detached goroutines to enforce deadlines.
- Dependencies remain caller-owned. Health checks must not close resources, mutate application data, enqueue jobs, run migrations, or implicitly enable omitted providers.
- Checks and tests must be deterministic; use channels and `testing/synctest`, not sleeps for synchronization.
- Format with `make fmt`; run `make test`, `go test -race ./...`, and `make lint` after implementation. No dependency changes are planned.
- Implementation belongs on a feature branch, never `main`; preserve unrelated work. This plan was prepared from clean `main` at `862aceb` on `docs/48-application-health-plan`.

## Proposed Behavior

| Condition | Liveness | Readiness |
| --- | --- | --- |
| New, setting up, setup complete, or booting | healthy | unavailable (`starting`) |
| Boot complete; every selected check succeeds | healthy | healthy |
| Only optional checks fail | healthy | degraded |
| Any required check fails, panics, or exceeds its deadline | healthy | unavailable |
| Overall probe deadline or caller cancellation | unchanged | unavailable (`timeout` or `canceled`) |
| Draining or executing shutdown hooks | healthy | unavailable (`draining`) |
| Terminal setup/boot failure, including its cleanup | unavailable | unavailable (`startup_failed`) |
| Shutdown complete | unavailable | unavailable (`stopped`) |

Liveness never executes dependency checks. An empty check list becomes ready after Boot; a SQL-free, cache-free, queue-free application remains supported. An optional failure produces degraded readiness and HTTP 200; required failures produce HTTP 503. Mark a dependency required when its failure should remove an instance from service.

Use a **2-second overall readiness budget** and **500-millisecond default per-check budget**. Zero selects those defaults; negative durations are configuration errors. A per-check override is capped by the overall budget and the caller's earlier deadline. These are cooperative limits, matching `web/middleware.Timeout`: arbitrary callbacks that ignore context cannot be forcibly stopped. Document this limitation and require context-aware driver calls.

Checks are immutable after construction, run serially in registration order, and may be called concurrently by separate probe requests. Callbacks must therefore be concurrency safe. Continue after individual failures; once the overall context ends, record remaining checks as skipped without invoking them. Do not add periodic polling, caching, retries, worker pools, or runtime registration in this issue.

`Server.Health("/health", authorize)` registers `GET /health/live`, `GET /health/ready`, and, only when `authorize` is non-nil, `GET /health/details`. Prefixes follow existing Router rules. GET also supports HEAD through the existing response helpers. Calling Health is optional; without it, no operational routes are registered.

Public responses contain exactly `{"status":"healthy"}`, `{"status":"degraded"}`, or `{"status":"unavailable"}`. Detailed responses contain aggregate status, a safe lifecycle/cancellation reason, and check names, statuses, durations in milliseconds, and fixed outcome codes. Never expose error strings, panic values, stack traces, configuration, connection strings, or credentials, even in detailed responses. Set `Cache-Control: no-store` on every health response.

The diagnostics callback performs authentication **and authorization**, before any readiness work. Give it a separate **2-second cooperative budget**, capped by the incoming request deadline. Preserve only an explicit `web.HTTPError` 401 or 403 status; other callback errors deny with 403, callback panics fail closed with a generic 500, and an exhausted authorization context returns a generic 503 without running checks. All denial bodies are fixed safe JSON. A missing callback leaves the details route unregistered; query parameters never enable details. The callback must not write a response and must honor its bounded request context.

Health routes use an explicit API scope and therefore require neither sessions nor CSRF keys. They inherit existing global and BeforeRouting middleware: applications must keep dependency-using authentication/session middleware scoped to business routes so probes stay accessible during outages. Do not introduce an implicit middleware bypass.

## Repository Integration

- `app/app.go`: `App`, `Options`, and `New` own the validated runner. Database, cache, and queue are currently optional; retain that behavior.
- `app/lifecycle.go`: `stateMu` and `phase` already distinguish startup, booted, stopping, stopped, and failed states. Read them directly under the lock; do not infer readiness from asynchronous lifecycle events.
- `web/server.go`: `prepare` boots the application before accepting requests. `serve` currently stops admission, drains tracked requests/native callbacks, then calls application cleanup. Add the readiness gate before admission stops.
- `web/router.go` and `web/response.go`: reuse API scopes, duplicate-route validation, route freezing, JSON rendering, and HEAD handling.
- `app/dispatch_readiness_test.go`: dispatch readiness is a separate, non-I/O contract and remains independent of deployment probes.
- Existing helpers: `newSQLFreeApp`, `newMockApp`, `testApp`, `prepare`, `request`, `lifecyclePlugin`, `blockingRegistrationPlugin`, and `routesPlugin`.

## File Structure

| Files | Responsibility |
| --- | --- |
| Create `health/health.go`, `health/runner.go`, `health/runner_test.go` | Public report/check types, validation, bounded execution, safe outcome classification |
| Create `health/dependencies.go`, `health/dependencies_test.go` | Explicit SQL and cache adapters |
| Modify `app/app.go`, `app/lifecycle.go`; create `app/health.go`, `app/health_test.go` | Constructor injection, lifecycle-aware reports, sticky readiness gate |
| Create `web/health.go`, `web/health_test.go`; modify `web/server.go` | Probe routes, authorized diagnostic projection, readiness-before-drain integration |
| Create `health/README.md`; modify `README.md`, `web/README.md`, `examples/stateless/main.go` | Public usage and deployment/lifecycle contract |

## Review Focus

1. A check returns nil after its deadline, or the caller cancels between checks: readiness must still fail; Task 1 pins both cases.
2. SQL/cache is absent or a cache interface contains a typed nil: unselected providers stay optional; explicitly selected invalid providers fail validation; Tasks 2 and 3 cover both.
3. Draining begins while a successful readiness check is in progress: the late result must not make the app ready again; Task 3 tests the race.
4. A callback fails or panics with private data, including during authorization: responses and health-generated logs must not contain that data; Tasks 1 and 4 use seeded secret markers.
5. Diagnostics are requested without authorization, including through HEAD or query switches: no check executes and no details escape; Task 4 tests the route and authorization boundary.

---

### Task 1: Add the bounded, immutable health runner

**Files:** Create `health/health.go`, `health/runner.go`, `health/runner_test.go`.

**Interfaces:**

- `type Status string`, with `Healthy = "healthy"`, `Degraded = "degraded"`, and `Unavailable = "unavailable"`.
- `Check` fields: `Name string`, `Optional bool`, `Timeout time.Duration`, `Run func(context.Context) error`. Required is the default (`Optional == false`).
- `Options` fields: `Timeout time.Duration`, `Checks []Check`.
- `Result` fields: `Name string`, `Status Status`, `Duration time.Duration`, `Code string`. Codes are `ok`, `error`, `timeout`, `canceled`, `panic`, and `skipped`; no raw error field.
- `Report` fields: `Status Status`, `Reason string`, `Checks []Result`. Normal check execution leaves Reason empty; overall context failure uses `timeout` or `canceled`.
- `New(options Options) (*Runner, error)` and `(*Runner).Check(ctx context.Context) Report`. `Runner` fields are private. `ErrInvalidOptions` is a documented sentinel.

- [ ] **Step 1: Write failing runner tests.** Use table tests for empty/successful reports, required versus optional errors, mixed failures (unavailable takes precedence), and deterministic registration ordering. `TestInvalidOptions` checks `errors.Is(err, ErrInvalidOptions)` for negative budgets, blank names, duplicate names, and nil callbacks. `TestOptionsAreCopied` mutates the input slice after New and asserts the registered checks remain unchanged.

  Core assertions in `TestRunnerRequiredFailure`, after a required callback returns `errors.New("SECRET_DB")`:
  ```go
  require.Equal(t, Unavailable, report.Status)
  require.Equal(t, "error", report.Checks[0].Code)
  require.NotContains(t, fmt.Sprint(report), "SECRET_DB")
  ```

- [ ] **Step 2: Verify failure.** Run `go test ./health -run 'Test(Runner|InvalidOptions|OptionsAreCopied)' -count=1`; expect missing package/API failures before implementation.
- [ ] **Step 3: Implement the types, validation, and runner.** Default and validate durations during New, copy registrations, and allocate independent reports per invocation. Create/cancel the overall context and each child context; never hold shared locks while invoking callbacks. Recover callback panics locally and classify them as failed checks without formatting panic values. Optional failures map to degraded; required failures map to unavailable. For skipped results, use unavailable for required checks and degraded for optional checks; an exhausted overall context always makes the aggregate unavailable.
- [ ] **Step 4: Add deadline, cancellation, and safety tests.** `TestRunnerDeadlines` uses `synctest.Test` and callbacks waiting on `ctx.Done()` to assert the 500ms default, overrides, caller deadline precedence, and the 2s total cap. `TestRunnerLateSuccess` returns nil after `<-ctx.Done()` and still expects timeout. `TestRunnerCancellationSkipsRemaining` cancels from a callback, asserts no later callback runs, and expects skipped results plus aggregate unavailable. `TestRunnerPanicIsSafe` seeds a secret marker in a panic and verifies only code `panic` remains. `TestRunnerConcurrentReports` checks concurrent invocations produce independent results. Also assert child contexts are canceled after successful callbacks return.
- [ ] **Step 5: Verify and commit.** Run `go test ./health -count=1` and `go test -race ./health -count=1`; both pass. Commit only these files as `feat(health): add bounded injectable readiness checks`.

### Task 2: Provide explicit, non-mutating dependency adapters

**Files:** Create `health/dependencies.go`, `health/dependencies_test.go`.

**Interfaces:** Consumes Task 1's `Check` and `ErrInvalidOptions`. Produces `SQL(name string, db *sql.DB) (Check, error)` and `Cache(name string, store cache.Cache) (Check, error)`. Both return required checks with the default timeout; callers can change `Optional` or `Timeout` before passing them to New.

- [ ] **Step 1: Write failing adapter tests.** `TestSQLCheck` enables `sqlmock.MonitorPingsOption(true)` and asserts exactly one `PingContext` call, healthy/unavailable reports, and cancellation propagation. `TestCacheCheck` uses a recording cache stub: only `Has` is allowed, both `(true, nil)` and `(false, nil)` succeed, and an injected error fails readiness. Reject nil SQL pointers and nil/typed-nil cache interfaces with `ErrInvalidOptions`.

  Assertions in `TestSQLCheck` after constructing the adapter and runner, with `mock.ExpectPing()`:
  ```go
  require.Equal(t, Healthy, runner.Check(t.Context()).Status)
  require.NoError(t, mock.ExpectationsWereMet())
  _, err := SQL("db", nil)
  require.ErrorIs(t, err, ErrInvalidOptions)
  ```

- [ ] **Step 2: Verify failure.** Run `go test ./health -run 'Test(SQLCheck|CacheCheck)' -count=1`; expect undefined adapter functions.
- [ ] **Step 3: Implement adapters.** SQL calls `db.PingContext(ctx)`. Cache calls `store.Has(ctx, "__hypercube_health__")` and ignores the existence boolean. Validate nonblank names and nil collaborators when constructing adapters, using the existing typed-nil helper. Neither adapter closes resources or performs writes. The sentinel cache key is only a connectivity/read probe, not proof of write availability. Queue/broker, storage, and other checks use injected closures over context-aware client APIs; do not invent a universal queue ping or use destructive queue operations.
- [ ] **Step 4: Verify and commit.** Run `go test ./health -count=1`. Assert the recording stub reports zero mutations and zero closes, and sqlmock expectations contain no SQL statements. Commit as `feat(health): add explicit SQL and cache probes`.

### Task 3: Combine health reports with application lifecycle and draining

**Files:** Modify `app/app.go`, `app/lifecycle.go`; create `app/health.go`, `app/health_test.go`.

**Interfaces:** Consumes `health.New(health.Options)` and `(*health.Runner).Check(context.Context) health.Report`. Produces `Options.Health health.Options`, `(*App).Liveness() health.Report`, `(*App).Readiness(ctx context.Context) health.Report`, and `(*App).MarkUnready()`.

- [ ] **Step 1: Write failing lifecycle tests.** `TestHealthLifecycle` exercises the entire behavior table using `newSQLFreeApp` and channel-controlled Register/Boot/Shutdown callbacks. `TestHealthStartupFailure` covers setup and boot errors and a startup panic, including while failure cleanup is blocked. Assert liveness never increments the dependency-check counter and readiness runs no checks before Boot or after MarkUnready. `TestHealthOptionsValidation` asserts invalid checks are rejected by `app.New` without leaked event workers.

  Initial assertions in `TestHealthLifecycle`, with `a := newSQLFreeApp(t)`:
  ```go
  require.Equal(t, health.Healthy, a.Liveness().Status)
  require.Equal(t, health.Unavailable, a.Readiness(t.Context()).Status)
  require.NoError(t, a.Setup(t.Context()))
  require.NoError(t, a.Boot(t.Context()))
  require.Equal(t, health.Healthy, a.Readiness(t.Context()).Status)
  a.MarkUnready()
  require.Equal(t, "draining", a.Readiness(t.Context()).Reason)
  require.Equal(t, health.Healthy, a.Liveness().Status)
  ```

- [ ] **Step 2: Verify failure.** Run `go test ./app -run '^TestHealth' -count=1`; expect missing methods/options.
- [ ] **Step 3: Implement constructor injection and lifecycle projection.** Construct/validate the runner before creating the event bus in `app.New`; an empty `Options.Health` is valid. Store the runner and a sticky `draining` boolean on App. Derive reports under `stateMu`, prioritizing startup failure, stopped, draining/stopping, then startup/booted state. MarkUnready only sets the readiness gate, is idempotent, does not invoke cleanup, and cannot be reversed by Boot. Readiness snapshots lifecycle state, executes the runner unlocked only when booted and accepting work, then rechecks lifecycle state before returning. It must never wait for startup to finish.
- [ ] **Step 4: Integrate direct shutdown and test concurrent transitions.** In Shutdown, reject an already-canceled context first, then mark unready before waiting in `beginLifecycle`; this prevents a concurrent Boot from reopening readiness while shutdown waits. Preserve existing lifecycle errors and cleanup ordering. `TestHealthReadinessDuringDrain` blocks a check on a channel, calls MarkUnready, releases the successful check, and expects unavailable/draining. `TestHealthShutdownWaitingForBoot` confirms a valid shutdown request closes the gate before Boot finishes; an already-canceled shutdown does not change readiness. `TestHealthConcurrentReads` races reports with MarkUnready/Shutdown using joined goroutines and channels. Reuse optional-provider coverage to assert no implicit SQL/cache/queue checks or resource closes occur.
- [ ] **Step 5: Verify and commit.** Run `go test ./app ./health -count=1` and `go test -race ./app ./health -count=1`. Commit as `feat(app): expose lifecycle-aware liveness and readiness`.

### Task 4: Expose stateless probes and protected diagnostics

**Files:** Create `web/health.go`, `web/health_test.go`, `health/README.md`; modify `web/server.go`, `README.md`, `web/README.md`, `examples/stateless/main.go`.

**Interfaces:** Consumes Task 3's App methods. Produces `(*Server).Health(prefix string, authorize func(*Context) error) *Server`; private handlers project reports into public or detailed response DTOs. The details DTO uses `status`, optional `reason`, and `checks` entries with `name`, `status`, `duration_ms`, and `code`.

- [ ] **Step 1: Write failing HTTP tests.** `TestHealthPublicRoutes` checks the status/body matrix (healthy/degraded 200, unavailable 503), no-store, JSON, GET/HEAD, and no dependency calls from live. `TestHealthRoutesAreOptIn` checks absence by default, missing details registration with nil authorization, duplicate/conflicting routes through existing preparation errors, and ErrFrozen after preparation. `TestHealthRoutesWithoutProviders` constructs an app without SQL/cache/queue/sessions or a CSRF key and asserts successful stateless probes. `TestHealthMiddleware` asserts existing global and BeforeRouting policy still applies.

  Healthy-route assertions in `TestHealthPublicRoutes`, using existing web test helpers:
  ```go
  site := New(testApp(t, nil)).Health("/health", nil)
  response := request(prepare(t, site), "GET", "/health/live", "", "", nil)
  require.Equal(t, http.StatusOK, response.Code)
  require.JSONEq(t, `{"status":"healthy"}`, response.Body.String())
  require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
  ```

- [ ] **Step 2: Verify failure.** Run `go test ./web -run '^TestHealth' -count=1`; expect the missing Health method.
- [ ] **Step 3: Implement routes and safe projection.** Register the fixed suffixes in `s.API(prefix, ...)`; reuse router validation and `Context.JSON` for encoding/HEAD behavior. The details route invokes its authorization callback first with the bounded child request context, restoring the incoming request before response rendering; invoke Readiness only on successful, unexpired authorization. Render fixed safe JSON locally for authorization failures; do not pass collaborator error text to the configurable error renderer or logger. Use the configured overall/per-check readiness budget for the diagnostics checks, after the separate authorization budget. Public routes expose only aggregate status regardless of query strings or development mode. Document nonsecret check names as operator-controlled diagnostic labels.
- [ ] **Step 4: Add authorization and redaction tests.** `TestHealthDetailsAuthorization` covers denied 401/403, arbitrary errors, panics, and allowed access for GET and HEAD; assert denied requests execute zero checks. `TestHealthDetailsAreSafe` verifies named statuses/timings/codes, required versus optional failures, request-context propagation, and the absence of seeded error/panic/authorization secrets from responses and health-generated logs. Requesting `?details=true` on a public route must not change its schema. `TestHealthAuthorizationDeadline` uses `synctest` to verify the 2s authorization cap, an earlier caller deadline, cancellation, and a callback returning nil after its deadline; all return generic 503 and execute zero checks.
- [ ] **Step 5: Integrate and regression-test server draining.** In `Server.serve`, call `application.MarkUnready()` immediately after the termination select and before `tracker.stop()`/`http.Server.Shutdown`. Preserve request/native-callback joining and `ErrHandlersRunning`; admitted probe callbacks count as requests and finish before plugin cleanup. `TestHealthUnreadyBeforeHTTPDrain` blocks a business request, initiates cancellation, and asserts application Readiness is unavailable while the plugin is still running and Liveness remains healthy. Extend the drain regression to block an admitted readiness callback and confirm plugin cleanup waits for it. Use channels or a listener wrapper to observe shutdown; join every test goroutine. Once admission stops, existing 503 rejection applies to all new requests; the listener closes during drain, so continued HTTP access to liveness is not promised.
- [ ] **Step 6: Document and exercise usage.** Add `site.Health("/health", nil)` to the stateless example. Explain explicit SQL/cache adapter registration via `app.Options.Health`, optional checks, the timeout contract, authorization via a host-supplied callback, no raw diagnostics, and global middleware scoping. For embedded `Server.Handler` users, document `application.MarkUnready()` → stop admission and drain/join requests → `application.Shutdown(ctx)` → release caller-owned dependencies. Direct programmatic probe callers likewise own cancellation/joining of their calls. State that the current web server binds only after preparation, so startup probes see connection refusal until startup finishes; no additional management listener is part of this issue.
- [ ] **Step 7: Run final checks and prepare the PR.** Run `make fmt`, `make test`, `go test -race ./...`, and `make lint`; all pass. Run `git diff --check` and inspect the final diff for accidental dependency changes or raw error exposure. Commit as `feat(web): add health probes and authorized diagnostics`. Prepare a PR description referencing `Closes #48`, the behavior table, explicit dependency selection, and actual check results. Do not push or publish a PR unless requested.

## Acceptance Coverage

| Issue acceptance criterion | Deliverable |
| --- | --- |
| Separate process liveness from dependency readiness | Task 3 lifecycle table; Task 4 public route matrix |
| Injected checks with bounded contexts and safe responses | Task 1 runner, cancellation/deadline/panic tests; Task 4 response projection |
| Startup, shutdown, selected dependencies | Task 2 explicit adapters; Task 3 lifecycle/gate; Task 4 readiness-before-drain integration |
| Degraded/unavailable dependencies and authenticated diagnostics | Task 1 aggregation; Task 4 optional/required HTTP policy, authorization, and redaction tests |

## Planning Validation

This is a plan-only change. No application code or dependencies were changed, and implementation tests have not been run. Before execution, review the proposed timeout defaults, degradation policy, route names, and cooperative callback contract above; the issue does not prescribe those choices.
