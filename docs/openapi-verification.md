# OpenAPI integration verification

Core hook revision: `1d3273db21cf29ad28da96b242f773ddebcf02cf`.
Pinned companion revision: `2eade93bd3f439707676525d8974cd875934b738`.

All required checks passed after the relevant changes:

- `make fmt`
- `make test`
- `make lint` (0 issues)
- `go test -race -count=1 -timeout=5m ./...`
- `make ci-check` (all 5 jobs, including the pinned OpenAPI companion)
- `make ci-test` (all 5 jobs, including auth, both storage drivers and OpenAPI)

Direct core logs are `/tmp/openapi-core-test-verified.log`,
`/tmp/openapi-core-lint-verified.log` and `/tmp/openapi-core-race-verified.log`.
Final compatibility logs and exact revision manifests are in
`/tmp/hypercube-ci-xzyzh1lu`; final runtime logs and manifests are in
`/tmp/hypercube-ci-u9y5qlok`. Top-level summaries are
`/tmp/openapi-core-ci-handoff.log` and `/tmp/openapi-core-ci-test-handoff.log`.

Earlier sandbox attempts failed because shared caches were read-only or the
sandbox exhausted its disk quota. Successful core checks used writable host
caches. Those earlier failures were superseded by passing checks of the same
final Go implementation and final workflow configuration.

`Router.Stateless` was added to keep isolated documentation endpoints from
claiming a root API fallback namespace and changing unrelated browser errors.
The new companion compatibility workflow is manual during bootstrap: publish
the pinned companion commit and core hook revision before enabling it for PRs.
Neither repository nor either feature branch was published or pushed.
