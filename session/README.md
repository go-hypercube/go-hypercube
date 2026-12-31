# Shared sessions

Sessions store string keys and string values independently of HTTP or auth.
The application registers a cache-backed provider by default. Inject a provider
through `app.Options.Sessions` to select different storage or tokens.

```go
store, err := session.NewSQLStore(db, database.Postgres)
if err != nil { return err }
if err := store.EnsureSchema(ctx); err != nil { return err }
provider, err := session.New(session.Options{
    Store: store,
    Namespace: "myapp:sessions:",
    Lifetime: 2 * time.Hour,
    Timeout: 5 * time.Second,
})
if err != nil { return err }
```

Choose `session.CacheStore{Cache: cache}` for cache-only storage. For combined
storage use `session.CachedStore{Primary: store, Cache: cache, TTL: 30*time.Second,
Logger: logger}`. SQL supports PostgreSQL, MySQL, and SQLite. Schema setup is
explicit; `PruneExpired(ctx)` can be called by an application-owned schedule.
The provider starts no background workers and does not close injected resources.

Combined storage reads cache first, falls back to SQL on misses or cache failures,
and writes SQL before updating cache. Cache entries expire after 30 seconds by
default, capped by session expiry, and hits do not extend their TTL. Cache errors
are logged without session values. SQL errors fail the operation. Cached data and
revocation may be stale for the cache TTL; this mode does not provide immediate
cross-instance revocation. Auth separately checks its authoritative grants.

Concurrent requests use last-save-wins semantics with no cross-request lock or
atomic compare-and-swap. An already-running request can overwrite data or race
with invalidation; do not use session values as authoritative revocation state.
Cache-only storage loses sessions when entries are evicted. Namespace each
application separately.

## Issue and consume tokens

```go
data, err := provider.Create(ctx)
if err != nil { return err }
data.Put("language", "ar")
token, err := data.Save(ctx)
if err != nil { return err }
// Return token to the client only after Save succeeds.

loaded, err := provider.Load(ctx, token)
if err != nil { return err }
language, present := loaded.Get("language")
_, _ = language, present
```

`Create` is initially unsaved. `Save` returns the committed credential.
`Renew` rotates and persists credentials while retaining data; obtain the result
with `Save`. Rotation removes the old record before saving its replacement. If
the replacement save fails, the old token remains invalid and the caller must
reauthenticate. `Invalidate` deletes the record and prevents that handle from
saving again. `SetDeadline` updates expiry and rotates token credentials on save.
Every record's expiry is checked even if a backend retains expired bytes.

`Flash(key, value)` supplies a string on the next load through `Flashed(key)`.
Saving that loaded handle consumes the flash. Browser integration saves changed
sessions before the response. Structured values must be encoded explicitly;
the provider's own record encoding is JSON.

The default `RandomTokens` uses crypto/rand with 32 random bytes. Custom
`TokenStrategy` implementations supply `Generate(ctx, expiry)` and
`Validate(ctx, token)` and must generate unique, unpredictable credentials.
Only SHA-256 token digests are used as storage keys.

```go
keys, err := masters.Derive("session-jwt")
if err != nil { return err }
tokens, err := session.NewJWTKeyTokens(keys, "myapp", "myapp-api")
if err != nil { return err }
provider, err := session.New(session.Options{Store: store, Tokens: tokens})
```

JWT uses go-jose's HS256 signing and strict signature, type, issuer, audience and
time validation. Load `masters` with `config.AppKeys` and derive the `session-jwt`
keyring; retained masters keep older identified credentials valid. Standalone
integrations may instead inject a raw secret with `NewJWTTokens`. JWT
contains a random identifier and timing metadata; mutable values stay in storage.
JWT expiry has second precision. Each provider accepts its configured strategy;
changing strategies invalidates previously incompatible credentials.

## HTTP and authentication

Web routes automatically use cookie sessions with CSRF protection. General API
sessions require `web.BearerSessions(provider)` and explicitly issued tokens.
Auth API routes use `auth.RequireAuth(auth.BearerGuard)` instead: it validates
the access token and grant before opening data under the stable grant ID, so
refresh preserves values and revoked grants cannot access cached data.

`OpenID(ctx, id, expiry)` is a trusted integration API for that stable data. It
does not authenticate IDs and must never receive unverified client identifiers.
Trusted-ID records and bearer credentials occupy separate key spaces. The auth
package exposes `Service.SessionData` to perform the required grant check.

There is no migration from the former SCS encoding. Existing development
sessions are discarded. The string-only API replaces `Get(key) any` with
`Get(key) (string, bool)` and limits `Put` and `Flash` values to strings.

## SQL schema and datetime conventions

SQL stores select native types using `database.Dialect`: PostgreSQL uses
`TIMESTAMPTZ(6)` and `JSONB`; MySQL uses `DATETIME(6)` and `JSON`; SQLite uses
fixed-width UTC datetime text and JSON-validated text. Instants are normalized to
UTC and truncated to microseconds. MySQL connections must use
`parseTime=true&loc=UTC`, for example:

```text
hypercube:localtest@tcp(127.0.0.1:13306)/hypercube_test?parseTime=true&loc=UTC
```

Session keys remain case-sensitive strings, including their namespace. SQL expiry
is authoritative: `Save` writes the same normalized deadline into the JSON record
and expiry column; `Load` returns the expiry column's value. Values and flash data
retain their existing encoding and behavior.

Recreate an existing development `hypercube_sessions` table before calling
`EnsureSchema` for this schema. `EnsureSchema` is repeatable setup for the new
schema, not an upgrade of the previous integer datetime columns. Store
construction never changes or resets tables, and schema recreation discards
existing development sessions.

`web.BearerSessions(provider)` returns `(web.Middleware, error)`. Check the setup error before installing the middleware; nil or invalid providers are rejected. Browser routes require a valid explicit web or application session provider. Stateless API routes need neither cache nor sessions.

For application master keys, derive `session-jwt` with `config.AppKeys` and
`Ring.Derive`, then call `session.NewJWTKeyTokens(keys, issuer, audience)`.
New credentials carry the active `kid`; validation accepts only the identified
configured key while preserving type, issuer, audience, expiry and storage checks.
Keep previous masters until their credentials expire or are revoked. Existing
opaque random session credentials do not need application keys.
