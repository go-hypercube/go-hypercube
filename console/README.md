# Project commands

`console.Run` parses project commands before acquiring resources. Supply a factory
that constructs an unstarted app, registers host components, and returns its owned
scheduler, a lazy web factory, provider migration hook, and resource cleanup.
Factories must clean up partial failures themselves. No driver selection or
configuration lookup is implicit in this package.

The companion CLI builds and invokes the project's `cmd/app` entry point. You can
also compile and run that executable directly. Propagate signal cancellation to
Run. Map ErrUsage to exit status 2 and other errors to 1.

Commands: serve, routes, migrate up/status/down/rollback, seed run/status,
worker, command list/run, and schedule list/run. Use --help on each command.
`serve --addr` overrides the configured address. List/status commands support
--json. Migration and seeder status never invoke provider schema initialization.
Plugin registration and boot remain application code and may perform their own IO.

`outbox relay/status/retry/prune/reencrypt` uses the application's configured
outbox. Re-encryption is explicit, supports `--dry-run` and bounded
`--batch-size`, and defaults to a two-minute execution deadline. Status, retry,
prune and re-encryption complete Setup without starting plugin Boot hooks.
Custom administrative commands can implement `cmd.BootPolicy` with
`RequiresBoot() bool` returning false for the same setup-only behavior. Ordinary
commands retain Boot behavior. Setup and resource cleanup still run in both cases.

Serve and routes use web preparation so plugin routes are included. Workers and
schedulers run only through explicit commands. Memory queues are process-local;
use a persistent queue for communication between separate commands.

Run stops the scheduler, shuts down the application, then releases injected
resources with a fresh, bounded context. Schedulers must have bounded stop
settings; callbacks and worker handlers must honor cancellation. If web returns
ErrHandlersRunning, resources remain open so live handlers retain their services;
the process owner must arrange eventual termination or cleanup after draining.

Commands may return a result implementing `cmd.PartialResult` to explicitly permit
JSON progress output when returning an error. Such results must contain only safe
diagnostic counts. Other failed command results remain private.
