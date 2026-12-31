# Standalone configuration loader

The loader supplies values only when application code explicitly calls it.
Services and app.New accept typed options and never read named settings.
Map loaded values into those options in application code. Environment variables
in runnable examples are conventions owned by those examples.
# Application keys

`config.AppKeys(values)` explicitly validates a persistent Base64-encoded 32-byte
`APP_KEY` and optional `APP_PREVIOUS_KEYS` JSON array containing at most eight
retained masters. Missing or malformed keys fail without generating replacements
or exposing values in diagnostics. The loader applies normal environment
precedence. See [application master keys](../appkey/README.md) for purpose
derivation and safe rotation procedures.
