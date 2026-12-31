# Application master keys

Configure one random, persistent Base64-encoded 32-byte `APP_KEY` per application.
`APP_PREVIOUS_KEYS` is an optional JSON array of retained Base64 masters (at most
eight); use `[]` when there are none. Never generate replacement keys at startup.
Environment variables override dotenv values, including explicitly empty values.

```go
masters, err := config.AppKeys(values)
if err != nil { return err }
keys, err := masters.Derive("job-payload")
if err != nil { return err }
protector, err := payload.FromKeys(keys, false)
```

HKDF-SHA256 derives independent 32-byte keys using the stable info prefix
`hypercube/appkey/v1/` followed by the purpose. Standard purposes are `csrf`,
`job-payload`, `outbox-intent`, `auth-encryption`, `auth-proof`, `storage-grants`,
`session-jwt`, and `broadcast-tickets`. The raw master is never used for signing or
encryption. Key IDs are full hexadecimal SHA-256 master fingerprints and remain
stable when a master becomes inactive. Key containers copy input, return detached
output, expose no mutable shared state, own no goroutines and redact formatting
and JSON. Callers must still keep explicitly extracted key bytes private.

## Rotation

1. Prepare a fresh master and distribute it as an inactive key to every web,
   worker, relay and maintenance process while retaining the current writer key.
2. After every reader recognizes the prepared key, activate it everywhere,
   retaining the former active master in `APP_PREVIOUS_KEYS`.
3. Run `hypercube outbox reencrypt --dry-run`, then `hypercube outbox reencrypt`.
   For auth, run its `reencrypt-keys` command under namespace `auth`.
4. Retire an old master only when no retained ciphertext, pending or dead-lettered
   jobs, unexpired tokens or links, challenges, or recoverable backups need it.

Changing the active master does not rewrite existing data. Re-encryption commands
are explicit, bounded and restartable; cancellation may leave committed progress.
Database maintenance cannot rewrite jobs already handed off to external queues or
old backups. Auth proof hashes cannot be re-encrypted and must expire. Removing a
needed master makes its data unavailable until the exact key is restored.

Browser forms retain their CSRF token during cookie re-signing. JWTs and signed
storage links identify their signing key and accept configured retained keys.
Never share application masters across unrelated applications. External provider
credentials and operator access credentials remain independent.
