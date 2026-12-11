# Hypercube Auth

Configurable email/phone password authentication, browser sessions, opaque or JWT API
tokens, Google/Apple/OpenID Connect sign-in, and optional TOTP MFA.

The plugin owns a minimal `auth_users` table: UUID, creation/update timestamps,
and an optional disabled timestamp. Verified identifiers, passwords, external
accounts, MFA factors, recovery codes, and grants live in separate tables.
Profiles, permissions, and organization membership can reference the user UUID.

## Install and configure

Auth ships as the optional `github.com/go-hypercube/go-hypercube/auth` package.
It uses the normal plugin lifecycle and installs routes only after explicit registration.

Start from `DefaultOptions()` or `OptionsFromConfig(application.Config())`.

Built-in API messages, browser screens, and email/SMS text use the shared
[application translator](../i18n/README.md). Every built-in message can be
overridden through application catalogs. Standalone services can configure
`Options.Translator`; plugins inherit `app.Options.Translator`. Queued deliveries
capture `Message.Locale`, and custom delivery templates receive that metadata.
Register the plugin before application setup:

```go
options, err := auth.OptionsFromConfig(application.Config())
if err != nil {
    return err
}
options.UI = true
options.LoginRedirect = "/auth/account"
var limiters []*sqllimit.Limiter
options.NewRateLimiter = func(namespace string, policy ratelimiter.Policy) (ratelimiter.Limiter, error) {
    limiter, err := sqllimit.New(application.DB(), sqllimit.Dialect(application.Dialect()), policy, namespace)
    if err != nil {
        return nil, err
    }
    limiters = append(limiters, limiter)
    return limiter, nil
}
authentication, err := auth.New(options)
if err != nil {
    return err
}
if err := application.UsePlugin(authentication); err != nil {
    return err
}
```

Apply migrations with the existing application migration lifecycle
(`Setup`, then `MigrateAllUp`). Serving traffic does not automatically migrate.
The factory above uses `sqllimit` for
`github.com/go-hypercube/hypercube-ratelimiter-sql` and `ratelimiter` for the
framework's `ratelimiter` package. `Setup` constructs the four limiters. During
deployment migration, also call `limiters[0].Migrate(ctx)` with a bounded context;
all SQL limiter instances share one schema. The runnable example's `-migrate`
command installs both schemas.
Default SQL storage supports PostgreSQL, MySQL/InnoDB, and SQLite. Enable SQLite
foreign keys and use WAL, a busy timeout, and `_txlock=immediate` with the
`mattn/go-sqlite3` driver.

Copy `examples/auth/.env.example` to `.env`, configure SMTP, and generate **separate** random
32-byte keys for `APP_KEY` and `AUTH_KEYS` using `openssl rand -base64 32`.
Then run the included SQLite example:

```sh
go run ./examples/auth -migrate
go run ./examples/auth
```

The example enables the bundled forms at `/auth/login`, `/auth/register`,
`/auth/password/reset`, and `/auth/account`. Its memory cache is for local
development; production instances should share a session cache. Its rate limits
use SQL and are shared by instances using the same database and namespaces.

## Protect routes and consume users

```go
site.API("/api", func(r *web.Router) {
    r.Get("/profile", func(c *web.Context) error {
        principal, _ := auth.Current(c.Request.Context())
        return c.JSON(200, map[string]string{"user_id": principal.UserID})
    }).Middleware(auth.RequireAuth(auth.BearerGuard))
})

site.Web(func(r *web.Router) {
    r.Get("/billing", billing).
        Middleware(auth.RequireAuth(auth.SessionGuard),
            auth.RequireVerified(auth.Email),
            auth.RequireMFA(),
            auth.RequireRecentAuth())
})
```

Use `Load(guard)` for optional authentication and `Guest(guard)` for guest-only
routes. Requirement middleware follows `RequireAuth`; it never authenticates a
pending MFA challenge. Browser routes read cookies only. API routes read the
Bearer authorization header only.

With custom browser screens, GET `/auth/csrf` first, retain its cookie, and send
the returned `csrf_token` in `X-CSRF-Token` on subsequent browser mutations.

Dependent plugins declare `plugin.DependencyDesc{ID: "auth", Version: "v0.1.0"}`
and resolve `auth.UserDirectory` or `*auth.Service` from the shared container.
The context principal contains the stable user ID, grant ID, authentication
method, and authentication/MFA timestamps.

## Features and defaults

| Option / configuration | Default |
| --- | --- |
| `AUTH_EMAIL`, `AUTH_REGISTRATION`, `AUTH_WEB`, `AUTH_API` | true |
| `AUTH_PHONE`, `AUTH_UI` | false |
| `AUTH_MFA` | `disabled`; also `optional`, `required` |
| `AUTH_SESSION_LIFETIME` | 2h |
| `AUTH_REMEMBER_LIFETIME` | 720h |
| `AUTH_ACCESS_LIFETIME` | 15m |
| `AUTH_REFRESH_LIFETIME` | 720h, absolute per grant |
| `AUTH_CHALLENGE_LIFETIME` | 10m |
| `AUTH_RECENT_LIFETIME` | 5m |
| `AUTH_CHALLENGE_ATTEMPTS` | 5 unsuccessful attempts |
| `AUTH_IDENTIFIER_ATTEMPTS` / `AUTH_IP_ATTEMPTS` | 5 / 30 per minute |
| `AUTH_RESEND_COOLDOWN` | 1m |
| `AUTH_HASH_CONCURRENCY` | 4 per process |
| `AUTH_DELIVERY_TIMEOUT` | 10s |
| `AUTH_WEB_PREFIX` / `AUTH_API_PREFIX` | `/auth` / `/api/auth` |

The active keyring entry is selected by `AUTH_ACTIVE_KEY`. `AUTH_KEYS` is a
comma-separated list of `id:base64` entries. Keep prior keys while TOTP factors or
temporary encrypted proofs still use them. Removing an old key without migrating
its records makes those proofs unavailable; the plugin does not silently remove
MFA. The keyring is separate from Hypercube's CSRF key.

Email is trimmed and lowercased; provider-specific aliases are not stripped.
Phones must use international `+countrycode...` notation. Passwords contain
15–128 Unicode characters, without trimming or normalization. Argon2id defaults to
19 MiB, two iterations, and one lane; configure `Argon2id` or supply a
`PasswordHasher` for different policies or legacy hashes.

Registration verifies ownership before creating the user/password. Both verified
identifiers on one user share the same password. Adding a password to an OAuth
account requires recent authentication and a verified local identifier.
Password recovery never creates a password for an OAuth-only account.

Credential changes revoke grants and pending challenges. MFA enrollment must be
confirmed before becoming active; enrollment also revokes older grants.
Recovery codes are shown once, stored as hashes, and consumed atomically.
Disabling the enrollment feature does not bypass an already-enrolled factor.
Lost passwords do not remove MFA. Recovery without any remaining factor belongs
to an application-defined support process.

## Rate limiting

`Options.NewRateLimiter` is required for both plugin and standalone services.
Auth constructs each rule once per service and calls the returned
`ratelimiter.Limiter` with cost one:

| Namespace | Policy |
| --- | --- |
| `auth/ip` | `IPAttempts` per epoch-aligned minute |
| `auth/identifier` | `IdentifierAttempts` per epoch-aligned minute |
| `auth/mfa-enroll` | `ChallengeAttempts` per epoch-aligned minute, per account |
| `auth/resend` | One send per `ResendCooldown`, measured from the last admitted send |

Registration, login, recovery, OAuth/native starts, and password confirmation
share the appropriate IP and identity budgets. Identifier changes also share
an account-wide send cooldown, and destination cooldowns apply across registration,
recovery, and identifier changes. Failed proofs retain their separate,
transactional per-challenge attempt counters.

Supply a factory for the existing SQL, Redis, Valkey, or memory driver and
preserve the requested namespace and policy. Prefix namespaces to isolate
applications sharing a backend. Shared drivers use their backend clock;
`Options.Clock` governs authentication records and proofs. Memory factories must
reuse instances per namespace and policy to share budgets across services, and
can use the driver's injectable clock for deterministic tests.

Admission happens outside retryable auth transactions, with the caller's context
and a maximum of five seconds per check. Denials return `ErrRateLimited` and
HTTP 429. Backend errors stop the operation and preserve the underlying error.
Auth never retries admissions or refunds admitted quota after a later failure.

The application owns driver migrations, connections, and periodic
`DeleteExpired(ctx)` calls; `Service.Cleanup` prunes auth records only.
The example runs an hourly limiter cleanup worker with bounded operations and
cancels and joins it before closing the database. Rate counts must be between
one and one billion; `ResendCooldown` must be whole microseconds from 1us to 24h.

## API routes

All paths below are relative to `/api/auth`. Equivalent browser operations are
mounted below `/auth`, with CSRF protection and optional HTML responses.
Send JSON to API operations.

| Method and path | Input / purpose |
| --- | --- |
| POST `/register` | `kind`: email/phone, `value`; returns a challenge |
| POST `/register/complete` | `challenge`, `code`, `password` |
| POST `/login` | `kind`, `value`, `password`; browser also accepts `remember` |
| POST `/password/reset` | `kind`, `value`; returns a challenge with a generic response |
| POST `/password/reset/complete` | `challenge`, `code`, new `password` |
| POST `/mfa/complete` | `challenge`, `code`; `recovery: true` for a recovery code |
| POST `/mfa/enroll` | Recent authentication, or an `enroll_mfa` challenge |
| POST `/mfa/confirm` | `code`, plus `challenge` for required enrollment |
| POST `/refresh` | `refresh_token` |
| GET `/me`, `/identifiers`, `/providers`, `/sessions` | Authenticated account data |
| POST `/logout`, `/logout/all` | Current grant / every grant |
| POST `/sessions/revoke` | `id` from session listing |
| POST `/password/confirm` | Current `password`, and authenticator `code` if enrolled |
| POST `/password/change` | New `password`; recent authentication |
| POST `/identifiers/start` | `kind`, `value`, optional `old_id` to replace |
| POST `/identifiers/complete` | `challenge`, `code`; recent authentication |
| POST `/identifiers/remove` | `id`; recent authentication |
| POST `/providers/unlink` | `id`; recent authentication |
| POST `/mfa/recovery`, `/mfa/disable` | Regenerate codes / remove optional MFA; recent authentication |

Login and registration return either a `principal` and API `tokens`, or
`challenge` plus `next: "mfa"` / `"enroll_mfa"`. A challenge is not an access
token. Never grant normal application access while `next` requires verification.

Refresh rotation is strict: clients must serialize refresh requests. Reusing a
refresh token, including a duplicate concurrent request, revokes the entire
grant. All access tokens from that grant then fail immediately.

## Google, Apple, OIDC, and mobile apps

Enable providers explicitly using the configuration in `examples/auth/.env.example`.
Generic OIDC accepts issuer/client credentials; typed `OIDC` options also expose
scopes and a custom HTTP client. Set `AUTH_BASE_URL` to the externally reachable
HTTPS origin. Register exact provider callback URLs:

```text
https://app.example.com/api/auth/callbacks/google
https://app.example.com/api/auth/callbacks/apple
https://app.example.com/api/auth/callbacks/oidc
```

External accounts are keyed by provider, issuer, and subject. Provider email
claims do not merge accounts or become local recovery identifiers. Link an
additional provider from an already authenticated account; the last enabled
usable login method cannot be removed.

Browser sign-in starts with POST `/auth/oauth/{provider}`. Linking starts with
POST `/auth/oauth/{provider}/link`. With `UI` enabled, these endpoints render a
handoff page with automatic navigation and a fallback link to the provider.
This ends the form submission before leaving the origin, so Chromium's
`form-action 'self'` policy permits the navigation. Screens use the `same-origin`
referrer policy to support browser CSRF checks without sending referrers to
external providers. Cross-site callbacks are isolated from ordinary browser
routes and cannot establish a session alone: completion must
prove the original browser binding. Apple's POST callback therefore works
without weakening CSRF on application forms.

For system-browser mobile sign-in:

1. Register an exact return URI in `AUTH_MOBILE_REDIRECTS`.
2. Generate a random PKCE verifier in the app. POST
   `/api/auth/oauth/{provider}` with `redirect_uri` and its S256 `code_challenge`.
3. Open the returned authorization URL.
4. Exchange the returned single-use `code` at `/api/auth/oauth/exchange`,
   including the original `code_verifier`. Process any local MFA challenge.

For native Google/Apple SDKs:

1. Configure trusted audiences in `AUTH_GOOGLE_NATIVE_CLIENT_IDS` or
   `AUTH_APPLE_NATIVE_CLIENT_IDS` (comma-separated).
2. POST `/api/auth/native/{provider}` with `client_id`.
3. For Google, pass the returned `nonce` to the SDK. For Apple, pass
   `nonce_sha256` as the authorization request nonce.
4. POST `/api/auth/native/complete` with `challenge` and `id_token`.
   Apple additionally requires its authorization `code`, which the backend
   exchanges and verifies. Process local MFA before using API credentials.

For native linking, start at the authenticated
`/api/auth/native/{provider}/link` endpoint. Configure Google's backend audience
and any trusted authorized-party client IDs in the native client allowlist.
Apple requires its team ID, key ID, PKCS#8 P-256 private key, web service ID,
and native app IDs. Client secrets are generated as short-lived signed JWTs.

Provider API access/refresh tokens are not retained. Account deletion and
upstream provider revocation are application-coordinated integrations; this
plugin exposes `DisableUser` to immediately deny access while that work runs.

## Customization and operations

- Replace `Sender` with your notification service. Built-in `Delivery` dispatches
  to SMTP (verified STARTTLS/implicit TLS) and Twilio adapters. Templates are
  replaceable on those adapters.
- Default delivery uses four bounded, plugin-owned workers and a bounded
  in-memory queue, keeping delivery timing out of recovery responses. Pending
  messages can be lost on process termination; users can request a new code.
  Supply a sender backed by your durable delivery system when needed.
- Replace `Views` using `ViewRenderer`, or JSON responses using `Respond`.
  Disable `UI` when building your own screens.
- `BeforeRegister`, `AllowLogin`, and `RequireMFA` are policy callbacks.
  They must be deterministic, safe for concurrent calls, and free of external
  side effects: transaction retries can invoke policy checks again.
- Subscribe to `auth.Event` through the shared event bus for safe event metadata.
  The plugin installs a structured audit-log subscription. Standalone services
  accept `Options.Events`; nil disables observation. No password, code, or bearer
  token is included. Events are asynchronous and best effort; callback failures
  never change authentication results.
- `ClientIP` defaults to the direct peer address. Supply a resolver that trusts
  only your configured proxy network when deployed behind a proxy.
- `Store` replaces persistence. It must provide serializable, retry-safe
  transactions and idempotent deletion. Custom stores own their migrations;
  default SQL migrations are registered only when the plugin creates its store.
- `DisableUser` is a trusted service operation. The application authorizes
  administrative access and coordinates permanent deletion with dependent plugins.
- Expired state is pruned hourly while the plugin runs. The registered
  `auth/cleanup` command and `Service.Cleanup` also support manual cleanup.
  Shutdown cancels and joins owned workers before releasing application resources.

Standalone `NewService` users must run `RunDelivery(ctx)` and cancel/join it
before closing storage. Plugin users get this lifecycle automatically.

## Verification

```sh
make test
go test -race ./...
make lint
go test ./auth -run TestSQLIntegration -v \
  -postgres-dsn='postgres://hypercube:localtest@127.0.0.1:15432/hypercube_test?sslmode=disable' \
  -mysql-dsn='hypercube:localtest@tcp(127.0.0.1:13306)/hypercube_test?parseTime=true&loc=UTC'
```

Alternatively set `POSTGRES_DSN` and `MYSQL_DSN`.
Database integration tests require databases without existing auth tables.
They create and remove only their own auth tables and limiter rows, leave the
shared limiter schema installed, and leave containers running.
Unit/protocol tests use SQLite, deterministic clocks, and local signed OIDC
test servers; production Google/Apple credentials are not needed.

## Shared session data

The application supplies `application.Sessions()` to auth by default. Override
`auth.Options.Sessions` for separate API data storage. Browser data uses the
web server's provider. Both expose string keys and string values through
`c.Session()`. `Get` returns `(string, bool)` so empty values remain distinguishable.

The plugin scope receives the application's session provider and translator
through constructor options and exposes them through `Sessions()` and
`Translator()`. These core dependencies use private fields rather than container
bindings. Auth still registers `*auth.Service` and `auth.UserDirectory` in the
shared container for middleware and dependent plugins.

`auth.RequireAuth(auth.BearerGuard)` validates the access token and current SQL
grant before attaching session data. Data is addressed by the stable grant ID,
so access-token refresh preserves it. Grant revocation, MFA requirements, and
disabled users are still checked against auth storage on every request, even
when general session data is cached. Data may remain stored until expiry after
revocation, but auth routes cannot access it. Use `Service.SessionData(ctx,
principal)` for the same checked access outside HTTP.

```go
r.Get("/preferences", func(c *web.Context) error {
    data, err := c.Session()
    if err != nil { return err }
    data.Put("language", "ar")
    return c.NoContent()
}).Middleware(auth.RequireAuth(auth.BearerGuard))
```

Auth middleware attaches data itself; `web.BearerSessions` is for credentials
issued directly by the general session provider and is not needed on auth routes.

Set `auth.Options.AccessTokens` to a `session.TokenStrategy` to select a custom
access token format. `session.NewJWTTokens(secret, issuer, audience)` provides
HS256 JWTs; use a separate random secret of at least 32 bytes. JWT access tokens
still have hashed records in the auth database and require an active grant.
Refresh tokens remain opaque, single-use credentials with transactional replay
detection. Password reset, OAuth challenges and MFA codes retain their existing
purpose-specific generation and validation.

Standalone `NewService` callers supply `Options.Sessions` if they need session
data. Application registration supplies it automatically. See
[shared sessions](../session/README.md) for storage selection and its consistency
limits. The auth database remains required even with cache-only session data.

## SQL schema and datetime conventions

SQL stores select native types using `database.Dialect`: PostgreSQL uses
`TIMESTAMPTZ(6)` and `JSONB`; MySQL uses `DATETIME(6)` and `JSON`; SQLite uses
fixed-width UTC datetime text and JSON-validated text. Instants are normalized to
UTC and truncated to microseconds. MySQL connections must use
`parseTime=true&loc=UTC`, for example:

```text
hypercube:localtest@tcp(127.0.0.1:13306)/hypercube_test?parseTime=true&loc=UTC
```

Account IDs and their references use PostgreSQL `UUID`, MySQL ASCII `CHAR(36)`,
and SQLite `TEXT`. Opaque grant IDs and credential hashes remain case-sensitive
strings. Auth datetime fields use `time.Time`, or `*time.Time` when optional;
SQL NULL represents missing timestamps. JSON datetime fields are RFC3339 strings,
with existing omission rules retained. Counters and `expires_in` remain integers.

The development `001_auth` migration defines this schema for fresh installations.
Recreate existing development auth tables and reset the corresponding auth
migration history before applying it. There is no conversion of the previous
integer datetime schema, and store construction never changes or resets tables.
Auth no longer creates `auth_rates`; rate state belongs to the selected limiter
driver, so recreate development schemas when switching from the old rate buckets.
