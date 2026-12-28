# Recording jobs

`jobtest.NewRecorder()` wraps a fresh memory queue and implements `queue.Queue`.
Use it as `app.Options.Queue`, or use the default `apptest.Harness.Jobs`.
Application and plugin dispatch still validate registration, namespaces, options,
and payload protection before reaching the queue. No worker starts automatically.

`Dispatches()` returns one detached `Dispatch` for every Push item, including
failed items and nil input messages. Payload and extra bytes are copied both on
recording and retrieval. Assigned IDs and encrypted payloads are retained;
driver-private state is discarded. Error identities remain available to
`errors.Is` and `errors.As`.

`AssertDispatchCount(t, namespace, name, count)` checks confirmed submissions for
one exact namespace and job; `AssertTotalDispatchCount(t, count)` checks all jobs.
The host namespace is `owner`; a plugin uses its registered name. Failed items
and batch-wide uncertain outcomes never inflate successful counts.

`Reset()` clears history without removing queued work. Concurrent methods are
safe; snapshots reflect submissions completed before retrieval. The embedded
memory queue also supports explicit delivery, settlement, statistics, and
visibility operations. Call `Push` on the recorder to retain submission history.

See the runnable [parallel dispatch example](../../examples/testing/testing_test.go).
