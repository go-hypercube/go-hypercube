# Application tests

`apptest.New(t, apptest.Options{})` returns an unstarted application with its own
configuration, discard logger, memory cache, cache-backed sessions, and recording
queue. Register plugins, jobs, and services before calling `h.Start(t.Context())`.
For HTTP tests, register routes and use `webtest.Prepare` instead.

Supply dependencies through `Options.App`; every supplied value wins over a
helper default. Databases, caches, queues, schedulers, and session stores supplied
by the test remain caller-owned. Register their cleanup before creating the
harness so application shutdown runs first. `NoDefaultCache` suppresses the
helper-created cache and derived sessions; explicit `App.Sessions` still works.
`NoDefaultQueue` suppresses the recorder. `h.Jobs` is nil whenever the default
queue is replaced or disabled.

`NewConfig(map[string]string{...})` copies its input and never reads the process
environment. Missing and invalid typed lookups match `config.ErrMissingKey` and
`config.ErrInvalidValue`. Explicit `Options.App.Config` is used as supplied.

`Start` runs Setup then Boot, synchronously. Startup observes the supplied
context, the owning test's cancellation, and a five-second default deadline.
`StartupTimeout` and `CleanupTimeout` override the normal five-second budgets.
Hooks must cooperate with cancellation. Framework startup-failure cleanup keeps
its independent thirty-second cap.

Automatic cleanup runs with a fresh context, shuts down the app before its owned
cache, and reports combined errors. Explicit `Close(ctx)` returns those errors;
it is safe to repeat, including a fresh attempt after an earlier canceled close.
Workers and schedulers require explicit startup and must be stopped by their
owner before closing the harness. Recording dispatches alone never runs a job.

See the runnable [application and parallel tests](../examples/testing/testing_test.go),
[dispatch integration tests](dispatch_test.go), and
[HTTP helpers](../web/webtest/README.md).
