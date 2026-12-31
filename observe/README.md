# Live observation hooks

The optional `observe.Instrumentation` interface records production telemetry without
adding OpenTelemetry dependencies to core. Set `app.Options.Instrumentation`; plugin
scopes inherit it. Standalone companion services accept the same interface. A nil
observer leaves instrumentation inactive. Existing event notifications and Inspect
history remain independently available.

Start returns an execution context and a scope. Nested operations must use that
context. Observers must return a descendant of the supplied context with unchanged
cancellation and deadline; invalid replacement contexts are ignored. Scope callbacks
are serialized, panic-isolated, and terminal completion occurs at most once. Callbacks
must return promptly, perform no blocking export I/O, and own any asynchronous work.

Metadata contains selected scalar registration names and fixed outcome/error classes,
never request objects, payloads, raw error values, or previews. `Classify` does not
format errors. Instrumentation must apply its own finite attribute policy; caller
supplied identifiers must not become metric dimensions. `event.Suppress` excludes
observation infrastructure and prevents feedback loops.

HTTP extracts W3C trace context before middleware and records registered route
patterns after response rendering. Queue producers write a bounded, versioned carrier
into `Message.Extra`; consumers extract before preparation and observe handler and
confirmed settlement stages. Retry and dead-letter/redrive preserve the original
producer carrier. Invalid carriers are ignored without changing job execution.

See the optional `github.com/go-hypercube/hypercube-otel` module for the OpenTelemetry
adapter, borrowed provider setup, SDK-owned OTLP helper, client wrappers, metrics,
export configuration and shutdown examples. Drain application users before flushing
or closing telemetry. Export failure, sampling, buffer overflow and process exit can
lose telemetry; it is not an audit ledger or an execution correctness mechanism.
