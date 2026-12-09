# Events/observers implementation plan

Approved in conversation on 2026-12-09 for issue #6.

Goal: a core, app-owned event bus supporting typed cross-plugin notifications and
future debug monitoring, with asynchronous per-listener workers, bounded queues,
and drop-newest/report overload behavior. Notifications never affect operation
results. No dashboard, storage, distributed transport, or durability guarantees.

Defaults: 256 pending notifications per listener, five-second cooperative callback
timeout, thirty-second capped teardown/flush. Exact concrete Go-type subscriptions
and observe-all metadata subscriptions. Payloads are immutable by contract.
Publisher context values survive request cancellation; listener timeout and
subscription cancellation control callback execution. No replay.

Implementation stages:

1. Independent event bus, clients, subscriptions, stats, diagnostics, flush and close.
2. App ownership and scoped clients for plugins, jobs, commands, and seeders.
3. App/plugin lifecycle publishers, draining listeners before resource cleanup.
4. Migration item/batch, command and seeder publishers, including partial progress,
   skipped seeders and bookkeeping failures.
5. Worker, dispatch, delivery/settlement and scheduled execution publishers.
6. Replace auth.OnEvent and WorkerOptions.OnJobEvent with shared-bus subscriptions;
   retain authentication policy hooks, worker ErrorHandler, and existing event DTOs.
7. Documentation, deterministic regression tests, formatting, full tests, lint,
   race tests and independent read-only review.

Stop workers/scheduler before app shutdown. Plugin listeners stop before resources
are released; host observers retain shutdown notifications, then drain. If a plugin
listener cannot join by deadline, skip plugin cleanup rather than invalidate its
resources. Callbacks must honor cancellation; Go cannot forcibly terminate them.
Host observers must not depend on plugin resources during teardown.

Validation: type identity, wildcard metadata, no replay, namespace/app isolation,
FIFO admission, overflow/slow-listener isolation, callback failure/panic/timeout,
nested publication, concurrent admission/closure, flush watermarks, startup rollback,
teardown deadlines, postcommit state changes, retry deduplication, and every event
family. Required commands: make fmt, make test, make lint, go test -race ./....
