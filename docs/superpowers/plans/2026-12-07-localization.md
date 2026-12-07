# Localization Implementation Plan

> **For agentic workers:** Use superpowers:executing-plans to implement this plan task by task. The user approved implementation of the conversation's localization design.

**Goal:** Translate all framework-owned user-facing messages and permit application overrides of every catalog entry.

**Architecture:** One immutable application translator wraps go-i18n/v2. Context carries translator and locale; queued auth deliveries capture locale explicitly. Embedded English and Arabic JSON catalogs load before application catalogs.

**Tech Stack:** Go, go-i18n/v2, x/text/language, embed, io/fs, html/template.

**Spec:** Approved conversation plan, reproduced in the requirements below.

## Global Constraints

- English fallback, shipped English and Arabic; all application catalogs override built-in entries by ID and language.
- Locale priority: explicit context, application resolver, Accept-Language, configured default.
- Translate framework HTTP/auth/validation/browser/email/SMS messages; preserve diagnostic text, sentinel identity, machine codes, submitted values, and escaping.
- Validation API entries become `{code,message}`; browser flash retains untranslated violations until the destination request.
- Catalog construction validates syntax. Missing messages or interpolation errors return errors; emergency HTTP failures retain an independent English fallback.
- Application owns arbitrary response translation and background-job locale persistence. No user preference schema, SQL migration, or runtime catalog mutation.
- Document symbols and fields; deterministic tests; make fmt/test/lint and race verification.

## Review Focus

- Every built-in catalog entry must be overridable, including auth accessibility and delivery copy.
- Regional/header negotiation must not accidentally choose an unsupported language or override an explicit locale.
- Background delivery must preserve locale after the request ends.
- Flash validation must translate after redirects, without retaining confidential field values.
- Broken application translations must not produce partial HTTP output or break the emergency renderer.

## Tasks

### Task 1: Translation service

**Files:** `i18n/` core, context helpers, catalogs and tests; `go.mod`, `go.sum`.
**Interfaces:** `Message{ID, Data, PluralCount}`, `Options{DefaultLocale, Catalogs}`, `New`, immutable `Translator.Translate`, locale matching, context helpers.

- [x] Write failing tests for overrides, fallback, plural data, invalid templates, missing variables and locale matching; run `go test ./i18n` and confirm missing behavior.
- [x] Implement startup catalog loading/validation and context-bound translation.
- [x] Run `go test ./i18n`; expected PASS.

### Task 2: Application and HTTP integration

**Files:** application wiring; web locale/error/validation helpers; HTTP middleware and tests.
**Interfaces:** app translator option/accessor, web locale resolver, `Context.T/Locale`, template helpers, `AbortLocalized`, typed validation violations.

- [x] Write failing tests for app overrides in HTTP, early errors, negotiation, validation and redirects.
- [x] Bind shared translator and resolve locale before routing. Migrate framework error strings; localize shutdown and codec-failure responses safely.
- [x] Render validation messages from preserved codes/parameters, including browser flash and template helpers.
- [x] Run `go test ./app ./web/...`; expected PASS.

### Task 3: Authentication integration

**Files:** auth service/options/plugin, delivery, views and tests.
**Interfaces:** standalone auth translator, queued `Message.Locale`, shared worker translation context, localized `ViewData` with locale/direction and separate choice values/labels.

- [x] Write failing tests for overridden auth API/UI text and queued locale preservation.
- [x] Migrate auth error/UI copy and dynamic labels to catalog descriptors. Translate default email/SMS bodies and MIME-encode subject headers.
- [x] Run `go test ./auth`; expected PASS.

### Task 4: Documentation and final verification

- [x] Document catalog format/overrides, handlers/templates, locale resolver, standalone delivery, explicit job locale and goi18n merge workflow.
- [x] Verify catalog coverage/placeholder parity, Arabic plurals and concurrent locale isolation.
- [x] Run `go mod tidy`, `make fmt`, `make test`, `make lint`, `go test -race ./...`; expected all PASS.
- [x] Obtain a fresh whole-change code review and address substantive findings with regression tests.

## Execution ledger

- Workspace: existing clean task branch `feat/l10n`; implementation remains in the user-provided checkout.
- Preflight: app, HTTP and auth share the translator/context API; no conflicting interfaces found.

- Task 1 complete: translation tests failed with missing package behavior, then passed after implementation.
- Task 2 complete: application/HTTP tests cover overrides, locale isolation, early failures, validation and redirects.
- Task 3 complete: auth API/UI overrides, queued locale preservation and MIME delivery tests pass.
- Task 4 complete: documentation, catalog coverage, full tests, lint and race checks pass.
- Final review: independent read-only reviewer identified regional rematching, nil plural data, repeated/wildcard headers, map-key retention, SMTP transfer encoding and fallback-header issues. Regression tests reproduced the failures; the fixes pass.
- Ruling: map entry violations use the collection's `[*]` path, retaining preceding static field names and slice indices. This prevents request-derived keys from entering flash storage; callers lose exact per-key error attribution for maps.
- Final verification: `go mod tidy`, `make fmt`, `make test`, `make lint` (0 issues), and `go test -race ./...` succeeded. `git diff --check` is clean.
- No deferred review findings. Changes remain uncommitted on the provided feature branch.
