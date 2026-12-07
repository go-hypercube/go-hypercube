# Localization

Hypercube ships English and Arabic catalogs for HTTP errors, validation, auth
screens, and email/SMS. The application owns one immutable translator. It wraps
`github.com/nicksnyder/go-i18n/v2/i18n` and uses `golang.org/x/text/language`.

## Override any framework message

Add the same message ID and language to an application JSON catalog. Application
entries load after framework entries, so every built-in entry can be replaced.
Entries you omit keep their framework translations.

```json
{
  "web.not_found": "We could not find that page.",
  "auth.ui.sign_in": "Access your account",
  "validation.required": "Please provide {{.Field}}.",
  "app.welcome": "Welcome, {{.Name}}!"
}
```

Name the file `en.json` or `app.en.json`. Use `ar.json` for Arabic and BCP 47 tags
such as `pt-BR.json` for other languages. Files are read recursively in lexical
order; later files override earlier entries for the same language and ID.
Only JSON files are loaded. Inspect the shipped [English](locales/en.json) and
[Arabic](locales/ar.json) catalogs for all available IDs and named parameters.

```go
//go:embed locales/*.json
var translations embed.FS

translator, err := i18n.New(i18n.Options{
    DefaultLocale: language.English,
    Catalogs: translations,
})
if err != nil {
    return err
}
options.Translator = translator // options is *app.Options
application, err := app.New(options)
```

The zero default locale selects English. A configured default must have a loaded
catalog. Construction rejects invalid catalogs and template syntax. Catalogs
cannot be mutated after construction; create a new translator for new catalogs.

## Handlers, errors, and templates

```go
text, err := c.T(i18n.Message{
    ID: "app.welcome",
    Data: map[string]any{"Name": "Nidal"},
})
if err != nil {
    return err
}
return c.Text(http.StatusOK, text)
```

`c.Locale()` returns the selected catalog language. Return
`web.AbortLocalized(404, i18n.Message{ID: "app.missing_record"})` to defer an error
translation until rendering. `web.Abort` accepts intentional literal text.
Custom `web.Options.ErrorHandler` callbacks can inspect `HTTPError.Localized` and
use `c.T`; they own the text they write.

Templates receive `t`, `locale`, and `dir` helpers. Pass an `i18n.Message` as data:

```html
<html lang="{{locale}}" dir="{{dir}}">
  <p>{{t .Welcome}}</p>
</html>
```

Translations are ordinary strings and remain subject to `html/template`
escaping. They do not become trusted HTML. Named template variables and
`PluralCount` are passed through to go-i18n:

```json
{
  "app.items": {
    "one": "{{.Count}} item",
    "other": "{{.Count}} items"
  }
}
```

```go
message := i18n.Message{
    ID: "app.items",
    Data: map[string]any{"Count": count},
    PluralCount: count,
}
```

Arabic supports `zero`, `one`, `two`, `few`, `many`, and `other` plural forms.
Messages fall back from the selected language to the configured default and then
English. Unknown IDs and invalid placeholder data return errors without partial
text. HTTP failures use a generic 500 response; emergency rendering remains
available even when an application overrides the normal 500 message incorrectly.

## Choose the locale

HTTP selection uses an explicit upstream context locale, the application's
resolver, weighted `Accept-Language`, then the configured default. Regional
preferences match supported catalogs. Unsupported or malformed input falls
through without rejecting the request. The framework does not read or write a
language cookie or query parameter automatically.

```go
site := web.New(application, func(options *web.Options) {
    options.LocaleResolver = func(r *http.Request) string {
        cookie, err := r.Cookie("preferred_locale")
        if err != nil {
            return ""
        }
        return cookie.Value
    }
})
```

The resolver runs once before routing, sessions, and CSRF. It can read upstream
request metadata but must not depend on a loaded browser session. Responses set
`Content-Language` and add `Accept-Language` to `Vary`. Applications selecting a
saved or cookie preference must also apply an appropriate cache policy, such as
private/no-store for personalized responses. Shutdown rejection uses only the
captured translator and request language, without calling the resolver.

## Validation and authentication

Validation API responses retain field paths and rule codes:

```json
{
  "message": "Validation failed",
  "errors": {
    "email": [{"code": "required", "message": "email is required."}]
  }
}
```

Messages use `validation.<tag>` with `Field`, `Param`, and `Rule` template data.
Unknown rules fall back to `validation.invalid`. Add catalog entries for custom
rules. Violations retain configured rule parameters rather than submitted values.
Map entry failures use the collection's `[*]` path rather than request-derived
map keys, preserving preceding static field names and slice indices.
Browser validation flashes unrendered violations; `fieldErrors` translates them
in the destination request's language.

Auth plugins inherit the application's translator. A standalone service can set
`auth.Options.Translator`. Auth responses keep their machine codes; custom view
renderers receive translated `ViewData`, its locale/direction, and choice labels
separate from submitted values.

Auth captures `auth.Message.Locale` before enqueueing. Workers restore that locale
and the shared translator before delivery. Built-in SMTP subjects use MIME
encoding and bodies use UTF-8. Existing SMTP/Twilio template hooks still override
their output and receive locale metadata. Custom hooks own their translations.

## Background work and standalone senders

```go
ctx = i18n.WithTranslator(ctx, application.Translator())
ctx = i18n.WithLocale(ctx, language.Arabic)
text, err := i18n.Translate(ctx, i18n.Message{ID: "app.welcome", Data: data})
```

Context helpers preserve cancellation and deadlines. Applications must save a
locale in their own queued job data and restore it in the worker. Direct SMTP or
Twilio callers can bind their translator to context and select a language through
`auth.Message.Locale`. Without an injected translator, standalone calls use the
immutable built-in defaults. Arbitrary response bodies, persisted user
preferences, logs, and internal diagnostic errors are not translated automatically.

## Translation workflow

Catalog files are the source of truth; Hypercube does not need a custom source
scanner. Add English messages to your source catalog and use go-i18n's merge tool:

```sh
mkdir -p translation-work
go run github.com/nicksnyder/go-i18n/v2/goi18n@v2.7.0 merge \
  -format json -sourceLanguage en -outdir translation-work \
  locales/en.json locales/ar.json
```

Translate the generated work files, merge the completed translations, and copy
the resulting active catalogs into your runtime catalog directory. Keep work and
unfinished translation files outside the embedded runtime filesystem: every JSON
file in that filesystem is loaded. Run tests before rebuilding the application.
