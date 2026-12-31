# Example settings

Environment settings used here are conventions owned by this example. Local
settings functions explicitly map the standalone config loader into typed service
options. Shared services never load these settings. Persistent keys and injected
resources remain the application owner’s responsibility. See the local settings
files for supported fields and parsing, and constructor options for validation.

Set a persistent Base64-encoded 32-byte `APP_KEY`, optional `APP_PREVIOUS_KEYS`
JSON array (maximum eight retained keys), and optional boolean
`JOB_PAYLOAD_REQUIRE_ALL`. This example derives the `job-payload` purpose and
never generates a replacement key at startup. See [master key rotation](../../appkey/README.md)
before removing retained keys needed by queued or dead-lettered jobs.
