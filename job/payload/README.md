# Job payload protection

Configure persistent application secrets before starting producers and workers:

- `JOB_PAYLOAD_REQUIRE_ALL`: boolean, default false.
- `JOB_PAYLOAD_ACTIVE_KEY_ID`: the encryption key ID.
- `JOB_PAYLOAD_KEYS`: a JSON object mapping IDs to base64-encoded 32-byte keys.

IDs use `[A-Za-z0-9][A-Za-z0-9._-]{0,63}`. Configured keys require an active
ID in the keyring. Duplicate JSON IDs, empty/incomplete settings, invalid base64,
IDs, and lengths are errors. Missing settings disable encryption. The library
never generates keys or consults APP_KEY or another subsystem's secrets.
Keys must persist in application configuration or an externally managed secret
source across restarts. Injected key provisioning remains the application's responsibility.

`app.New` selects `payload.FromConfig` unless `app.Options.JobPayloadEncryption`
is supplied. An injected protector overrides all these settings;
`payload.New(payload.Options{})` explicitly disables encryption. Protectors copy
the input map and key slices, have no reload or shutdown operation, and are safe
to share. Every call constructs independent AES-GCM state.

A job implements `RequiresPayloadEncryption() bool` to declare its policy. The
application snapshots it at registration. The effective policy is that declaration
OR RequireAll. Registration fails without an enabled protector. No dispatch
option can weaken policy. All framework dispatch entrypoints protect before
persistence; scheduled dispatches encrypt freshly on each enqueue.

See [the compiling example](../../examples/job-payload/main.go).

## Keys and rotation

**One persistent key is enough initially.** `Keys` is a map from key IDs to secret
keys. It allows multiple keys so you can rotate keys while jobs remain queued.
Each message is encrypted with exactly one key, selected by `ActiveKeyID`.

For example, let `A` identify your initial key and `B` identify a new key. Each ID
names a different persistent 32-byte secret; the IDs themselves are not secrets.

| Stage | Keys available | ActiveKeyID | Action |
| --- | --- | --- | --- |
| Start | A | A | Producers encrypt new jobs with A; workers decrypt with A. |
| Prepare rotation | A and B | A | Distribute both keys and restart all producers and workers. New jobs still use A. |
| Switch | A and B | B | Change the active ID and restart producers. New jobs use B; workers can still decrypt queued jobs using A. |
| Retire A | B | B | Remove A only after no retained or recoverable jobs need it, then restart all processes. |

Each encrypted message stores the ID of the key that encrypted it. A worker reads
that ID and looks up the matching key; it does not try every key in the map.
Changing `ActiveKeyID` affects new dispatches. Pending jobs, retries, and redrive
keep their original ciphertext and key ID.

Keep A while it is needed by pending, in-flight, dead-lettered, or recoverable
backup data. Removing A earlier makes those jobs unreadable until you restore
the same key material under ID A and restart workers. Restore missing keys before
redrive. Changing authenticated routing identity requires a new dispatch.

## Protocol

`Message.PayloadEncoding` is 0 for arbitrary plaintext bytes and 1 for encrypted
bytes. Drivers preserve every uint8 value; workers reject unsupported encodings.
Plaintext remains plaintext even when it begins with `HCJP`.

The version-one binary envelope is `HCJP`, version byte 1, algorithm byte 1
(AES-256-GCM), key-ID length byte (1–64), ASCII key ID, then 12-byte random nonce,
ciphertext, and 16-byte authentication tag. It uses standard-library
[`cipher.NewGCMWithRandomNonce`](https://pkg.go.dev/crypto/cipher#NewGCMWithRandomNonce).
Use fewer than 2^32 encryptions per key material across all producers.

The authenticated plaintext starts with a presence byte: 0 means nil and requires
no further bytes; 1 means non-nil, including empty. Other framing is invalid.
Associated data is exactly `hypercube.job-payload\x00`, encoding byte 1, the complete
header through key ID, then MessageID, QueueName, Namespace, JobName. Each string
is prefixed by its unsigned 64-bit big-endian byte length. MessageID, QueueName,
and JobName must be nonempty. Namespace may be empty. Attempt, delay, visibility,
Extra and DriverData are excluded. Malformed bounds are checked before key lookup.
No failed decryption falls back to plaintext or tries another key.

## Worker outcomes

Preparation consumes the existing attempt budget and completes before handler
start. Encrypted plaintext is separately allocated; ciphertext remains in the
original delivery for renewal, retry, dead-lettering, and redrive. Handlers may
mutate or retain their plaintext without affecting retained ciphertext.

Plaintext for protected jobs, unknown encoding, malformed or unsupported
envelopes, authentication failures, and invalid authenticated framing dead-letter
immediately. Unknown keys retry at most `min(5, max(1, MaxAttempts()))` deliveries,
using job backoff clamped from one second to five minutes. Exhaustion attempts
only dead-letter settlement. Cancellation uses existing retry settlement.
Preparation failure emits `payload_rejected`, with no handler start/finish event.
Handler retry/permanent policy remains in force after successful preparation.
Settlement failures retain delivery; visibility can cause another delivery.
Protected handler errors, panic values and stacks are suppressed by infrastructure
and replaced with fixed diagnostic reasons in logs, events and failure annotations.

## Confidentiality and deployment

Only payload contents are encrypted. IDs, routing names, encoding, key ID, sizes,
timing, attempt counts and Extra remain visible. Never put secrets in Extra or
routing metadata. Plaintext exists in trusted producer/worker memory and
handler-owned buffers. Application/handler logging remains your responsibility.
Raw `Queue.Push` is transport only; it does not enforce job policy. Workers reject
plaintext for protected jobs. Jobs permitted to accept plaintext have no downgrade
protection merely because a keyring exists. Encryption adds no replay prevention;
handlers must remain idempotent under at-least-once delivery.

Run producers and workers from the same application version. SQL `Migrate`
creates the current schema, including `payload_encoding`; it does not upgrade
older schemas. RabbitMQ/SQS use transport version 2, independently of payload
envelope version 1. Only the current transport version is supported.
