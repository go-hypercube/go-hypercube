# Events and observers

The event bus delivers in-process, best-effort notifications. Each subscription
owns a serial worker and a bounded queue. It does not persist, replay, retry,
or guarantee delivery. Use the job queue for durable background work.

```go
type OrderCreated struct {
    ID string
}

subscription, err := event.Subscribe[OrderCreated](application.Events(),
    event.ListenerOptions{Name: "orders.audit"},
    func(ctx context.Context, order OrderCreated) error {
        logger.InfoContext(ctx, "order created", "id", order.ID)
        return nil
    })
if err != nil {
    return err
}

// In a plugin, use scope.Events so the framework attaches its namespace.
if err := application.Events().Publish(ctx, OrderCreated{ID: "order-1"}); err != nil {
    return err
}
if err := subscription.Flush(ctx); err != nil {
    return err
}
```

`Observe` subscribes to every type and receives an `Envelope` containing `Source`,
`Time`, and `Data`. Typed subscriptions match the exact dynamic Go type:
`OrderCreated` and `*OrderCreated` are different. Interface-type subscriptions are
rejected; use `Observe` for general observation. Listener names are unique within
the subscribing namespace, across all event types.

An app creates and owns one bus. `App.Events()` returns its host client, whose
source is the reserved `owner` namespace. Plugin, command, job, and seeder scopes
expose `Events` clients using the owning plugin or host namespace. Subscriptions
can observe other plugins without a dependency declaration. Register host startup
observers before `Setup`; plugin listeners installed during `Register` receive
only later events. Callbacks may execute as soon as subscription registration
returns, so initialize resources first.

For standalone use, call `event.New(event.Options{})`, create clients with
`bus.Client("source")`, and always call `bus.Close(ctx)`. A nil standalone auth
`Options.Events` disables notifications. Auth plugins use their app's shared client.

## Delivery and overload

The defaults are 256 pending events per listener and five seconds per callback.
Configure application defaults through `app.Options.EventOptions` or override them
with `ListenerOptions.BufferSize` and `Timeout`. Zero uses defaults; negative
settings are rejected. `Options.ShutdownTimeout` caps flush/close waits at thirty
seconds by default; the app's own shutdown budget can end them sooner.

Publishing admits notifications without waiting for callbacks or buffer space.
A full queue drops the incoming notification only for that listener. Notifications
accepted by a listener are FIFO, including concurrent publishers. Listener
completion order across separate subscriptions is unspecified. No listeners means
no retained notifications or listener goroutines.

`Publish` returns `ErrNilEvent` for nil/typed-nil data, `ErrClosed` after bus
closure, and `ErrInvalidOptions` for an empty source. It returns nil for buffer
overflow or no matching listeners. Listener validation uses `ErrInvalidListener`
and `ErrDuplicateListener`; check sentinel errors with `errors.Is`.

`Subscription.Stats()` exposes accepted, delivered, dropped, error, panic, and
timeout counters. Dropped includes queued notifications discarded when shutdown
cancels delivery. Delivered includes callbacks that returned errors or panicked.
Counters remain accessible after closure. The worker logs failures and
rate-limited drop summaries outside the publication path. Diagnostics are not
published as events. Errors and panics do not stop other callbacks or change the
emitting operation's result; callbacks are not retried.

## Context and payload ownership

Callbacks retain the publishing context's values but detach from its cancellation
and deadline. Each invocation receives its own timeout and subscription shutdown
cancellation. This allows committed outcomes to be observed after a request ends.
Callbacks must honor cancellation: Go cannot forcibly terminate them, and a
callback that ignores its deadline holds up its own listener.

Payloads are not deep-copied. Publishers and listeners must treat them, including
referenced slices, maps, and pointers, as immutable after publication. Context
values used by observers must likewise be safe for background access. Framework
payloads are detached metadata snapshots; they omit raw job data, SQL, credentials,
and command arguments/results. Custom publishers are responsible for the data they
include. Migration execution errors retain detailed caller diagnostics but publish a safe
summary, including when wrapped by an enclosing command, plugin, or job. Other
error descriptions can contain application-provided text.

## Flush and shutdown

`Subscription.Flush(ctx)` waits for notifications accepted before that call.
`client.Flush(ctx)` flushes only subscriptions owned by that client namespace;
`bus.Flush(ctx)` flushes all current subscriptions. New or recursively published
notifications after the captured watermark are not included automatically.

`Subscription.Close(ctx)` stops admission and drains its accepted notifications.
If its wait budget ends, it cancels the active callback and discards remaining
queued notifications. A successful return guarantees worker exit; after a timeout,
a callback ignoring cancellation can still be running. Close is idempotent and
can be called again to wait for that callback. A listener may publish other events,
but must not flush or close itself from inside its own callback.

The app closes plugin-owned subscriptions before resource cleanup and leaves host
observers running through plugin shutdown notifications. Host callbacks must not
call app lifecycle methods or depend on plugin resources during teardown. The app
then stops new event admission and drains accepted callbacks before constructing
its final shutdown notification. That notification includes plugin cleanup and
listener-drain errors. Its own delivery uses the remaining shutdown budget and is
best effort; delivery failures cannot change the finalized shutdown result.
Standalone bus owners can use `CloseWithFinal(ctx, source, final)` for the same
ordering, with `final` constructing a payload from the drain result.
Plugin startup and shutdown panics finalize
observers and lifecycle state before the original panic value is rethrown. A panic
during startup-failure cleanup is retained in the returned cleanup error so it
cannot replace the original startup failure.

Stop workers and the scheduler before calling app
shutdown. Standalone owners must likewise stop publishers before bus closure to
retain final notifications. Bus closure rejects new publication/subscriptions.

## Framework payloads

| Type | Activity |
|---|---|
| `app.LifecycleEvent` | Actual setup, boot, shutdown transitions |
| `plugin.LifecycleEvent` | Register, boot, shutdown callbacks |
| `migration.Event` | Apply/revert execution, linked to its batch |
| `migration.BatchEvent` | Public migration invocation and committed item count |
| `cmd.Event` | Command execution, excluding arbitrary results |
| `seeder.Event` | Execution, bookkeeping failures, and already-run skips |
| `auth.Event` | Existing credential-free authentication event kinds |
| `app.WorkerEvent` | Worker invocation start and outcome |
| `app.WorkerErrorEvent` | Infrastructure errors reported through ErrorHandler |
| `job.DispatchEvent` | Enqueue start and outcome |
| `app.JobEvent` | Delivery, handler and confirmed settlement stages |
| `scheduler.Event` | Scheduled callback execution through framework APIs |

Most action payloads embed `event.Operation`: `ID`, `Action`, `Status`, `Duration`,
and detached `Error` text. Status is `Started`, `Completed`, `Failed`, or `Skipped`.
`app.JobEvent` preserves its existing kinds and settlement-operation enum, with
an attempt ID, worker ID, and elapsed duration. Auth retains its safe existing
payload and event names. Successful state-change notifications follow confirmed
commit, outside retryable transaction callbacks. Read-only registry/state getters
are not instrumented.

`auth.Options.OnEvent` and `WorkerOptions.OnJobEvent` have been removed; use typed
subscriptions instead. Authentication policy callbacks and worker ErrorHandler
retain their execution semantics.
