package i18n

import (
	"context"

	"golang.org/x/text/language"
)

type (
	// localeKey isolates the selected language from other context users.
	localeKey struct{}
	// translatorKey isolates the shared translator from other context users.
	translatorKey struct{}
)

// WithLocale selects a language without changing cancellation or deadlines.
func WithLocale(ctx context.Context, locale language.Tag) context.Context {
	return context.WithValue(ctx, localeKey{}, locale)
}

// Locale returns the explicit context language, or language.Und when none was selected.
func Locale(ctx context.Context) language.Tag {
	locale, _ := ctx.Value(localeKey{}).(language.Tag)
	return locale
}

// WithTranslator binds an immutable translator to work derived from ctx.
func WithTranslator(ctx context.Context, translator *Translator) context.Context {
	return context.WithValue(ctx, translatorKey{}, translator)
}

// FromContext returns the context translator or the shared built-in defaults.
func FromContext(ctx context.Context) (*Translator, error) {
	if translator, ok := ctx.Value(translatorKey{}).(*Translator); ok && translator != nil {
		return translator, nil
	}
	return Default()
}

// Translate uses the context's translator and locale, including standalone defaults.
func Translate(ctx context.Context, message Message) (string, error) {
	translator, err := FromContext(ctx)
	if err != nil {
		return "", err
	}
	return translator.Translate(ctx, message)
}
