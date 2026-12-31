# Master-key implementation verification

The implementation is recorded on the feature branches below. Verification used
the listed base commits plus the implementation changes before committing. No PR,
remote push, package publication, or remote CI success is claimed.

## Tested checkout combination

Tests used these base commits plus the corresponding working-tree changes:

| Repository | Branch | Base commit |
| --- | --- | --- |
| go-hypercube | feat/app-master-keys | dc2ae74c7fcd52b272689f72db994e0a65d121e4 |
| cli | feat/app-key-rotation | eff7a52386538d1d1797f3b488d40a15dc68d29e |
| hypercube-auth | feat/app-key-rotation | cae846ed3f151a304a05d128079827df3d2aa065 |
| hypercube-authorization | feat/app-key-rotation | 0a2c2fef521a5b51352770f571092967eaf75fb3 |
| hypercube-storage-local | feat/app-key-rotation | 529e46d946841742ef63c5b91364960cbcae94b5 |
| hypercube-broadcast | feat/app-key-rotation | 4bee63f9ae0739cc343ce0e3c027aa638502a0e2 |

Verification ran on Go 1.27.5, Linux/amd64. Writable workspace build, temporary,
module, checksum, and lint caches were used. Checksum verification stayed enabled.

## Completed checks

- `make fmt`, `make test`, `make lint`, and
  `go test -race -count=1 -timeout=5m ./...` passed in core, CLI, auth,
  authorization, local storage, broadcast, and the authenticated broadcast example
  (the example is a separate Go module).
- Core `go mod tidy` completed. Its only module change promotes the existing
  Gorilla securecookie version to a direct dependency; no checksum changes.
- Outbox re-encryption regression tests passed against SQLite, PostgreSQL, and
  MySQL, including nested protected jobs, dry-run candidates versus committed
  counts, cancellation, corruption, conditional-update conflicts, and leased rows.
- Auth's full unit/race suites passed with both `POSTGRES_DSN` and `MYSQL_DSN`
  enabled. Rotation covers TOTP secrets, OAuth fields, previous proof dependencies,
  retained keys, repeat passes, and preservation of authentication state. Live
  MySQL testing exposed and verified the fix for JSON-column comparisons.
- The generated adapter matrix passed for memory, SQLite/local storage,
  PostgreSQL, MySQL, Redis, Valkey, RabbitMQ, SQS, and S3 selections. SQL service
  runtime checks additionally ran through generated Inspect with SQLite,
  PostgreSQL, and MySQL. Memory Inspect also passed.
- `TestGeneratedOutbox` and `TestGeneratedKeyRotation` passed. Generated project
  tests used the exact core checkout through `HYPERCUBE_FRAMEWORK_DIR`, and the
  matching local-storage checkout through `HYPERCUBE_STORAGE_LOCAL_DIR`.
- Authenticated broadcast Go unit/race suites passed, including cross-process
  Redis, Valkey, and NATS workflows and retained-key ticket checks.
- Browser client `npm test` passed all 63 tests; `npm run test:browser` passed
  all seven real Chromium SSE/WebSocket cookie/bearer tests.
- `git diff --check` passed in all six repositories.

Interrupted runs after the power loss/OOM were rerun. Read-only cache failures
were resolved using writable caches. A Redis dependency download initially failed
with checksum-server resets/TLS timeouts; the unchanged case passed on retry.
Initial lint cache persistence warnings were resolved with writable lint caches.
No required suite was disabled or checksum verification bypassed.

## Ecosystem disposition

- Changed: core key/config helpers, CSRF and optional JWT verification, explicit
  outbox maintenance, console command capabilities, CLI key management and
  generated bootstrap/configuration, auth key purposes and maintenance, local
  signed grants, and affected authorization/broadcast examples and fixtures.
- Checked and unchanged: cache/queue driver contracts and implementations; they
  continue transporting the existing opaque encrypted payload envelopes. Generated
  adapter checks exercise their existing APIs.
- Checked and unchanged: Inspect access credentials, provider credentials, and
  per-store pagination identities remain independent. Generated Inspect runtime
  tests verify the integration without adding maintenance transition events.
- Checked and unchanged: Observe/OTel and OpenAPI need no vocabulary or schema
  changes. Maintenance uses existing command observations, safe counter reports,
  and confirmed SQL updates; HTTP routes and request/response schemas are unchanged.
- Documentation: updated repository READMEs, generated instructions, examples,
  and GoDoc. No documentation website was created.
- Persistence: no schema changes or automatic data resets. Legacy development
  secret configuration/ciphertext is not migrated. Rotation guarantees apply to
  the new master-key scheme. Re-encryption cannot rewrite external queues or
  backups, and proof hashes must expire before their old keys can be removed.

## Before publishing

1. Publish core master-key/config/console APIs.
2. Publish the matching local-storage and auth changes against that core revision.
3. Update the CLI's framework/local-storage catalog pins and companion example
   dependency selections to those actual published versions.
4. Run the generated suites with `HYPERCUBE_TEST_PUBLISHED=1`, without local
   replacements, and verify the final consumer/CI pins before shipping the CLI.

Current published pins do not establish readiness for these unreleased APIs.
Local checkout verification is complete; publication and published-pin validation
remain coordinated release steps.
