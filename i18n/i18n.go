// Package i18n translates catalog messages using immutable, application-scoped bundles.
package i18n

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	i18ntemplate "github.com/nicksnyder/go-i18n/v2/i18n/template"
	"golang.org/x/text/language"
)

// ErrMessageNotFound identifies a message absent from every applicable catalog.
var ErrMessageNotFound = errors.New("translation message not found")

// catalogs contains the framework's independently usable default translations.
//
//go:embed locales/*.json
var catalogs embed.FS

// defaultTranslator constructs the shared, immutable standalone defaults once.
var defaultTranslator = sync.OnceValues(func() (*Translator, error) { return New(Options{}) })

// Message identifies text to translate without retaining a rendered language.
type Message struct {
	// ID is the stable catalog key, such as web.not_found.
	ID string
	// Data supplies named template variables; callers must not mutate it during translation.
	Data map[string]any
	// PluralCount selects the language's plural form; nil selects nonplural text.
	PluralCount any
}

// Options selects the default language and application-owned translation overrides.
type Options struct {
	// DefaultLocale is used when no requested language matches; zero selects English.
	DefaultLocale language.Tag
	// Catalogs supplies optional JSON catalogs, named en.json or messages.en.json.
	// Files are read recursively in lexical order after the framework catalogs.
	Catalogs fs.FS
}

// Translator owns a frozen bundle safe for concurrent translation. Construct a new
// instance to change catalogs; neither the bundle nor its messages are exposed.
type Translator struct {
	// bundles isolates exact catalog languages from go-i18n regional rematching.
	bundles map[language.Tag]*goi18n.Bundle
	// messages records which languages explicitly define each key.
	messages map[language.Tag]map[string]bool
	// tags lists actual catalog languages rather than synthetic region tags.
	tags []language.Tag
	// matcher negotiates preferences against the available catalog languages.
	matcher language.Matcher
	// defaultLocale supplies the configured message and negotiation fallback.
	defaultLocale language.Tag
}

// New loads built-in catalogs, applies application overrides, and validates all
// template syntax before returning an immutable translator.
func New(options Options) (*Translator, error) {
	locale := options.DefaultLocale
	if locale == language.Und {
		locale = language.English
	}
	t := &Translator{bundles: make(map[language.Tag]*goi18n.Bundle), messages: make(map[language.Tag]map[string]bool), defaultLocale: locale}
	if err := t.load(catalogs); err != nil {
		return nil, err
	}
	if options.Catalogs != nil {
		if err := t.load(options.Catalogs); err != nil {
			return nil, err
		}
	}
	if len(t.messages[locale]) == 0 {
		return nil, fmt.Errorf("default locale %s has no messages", locale)
	}
	t.tags = append(t.tags, locale)
	var others []string
	for tag := range t.messages {
		if tag != locale {
			others = append(others, tag.String())
		}
	}
	slices.Sort(others)
	for _, tag := range others {
		t.tags = append(t.tags, language.Make(tag))
	}
	t.matcher = language.NewMatcher(t.tags)
	return t, nil
}

// load reads sorted JSON files and eagerly parses every plural template.
func (t *Translator) load(source fs.FS) error {
	return fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("read translation catalog %q: %w", name, err)
		}
		if entry.IsDir() || path.Ext(name) != ".json" {
			return nil
		}
		stem := strings.TrimSuffix(path.Base(name), ".json")
		localeName := stem[strings.LastIndex(stem, ".")+1:]
		locale, err := language.Parse(localeName)
		if err != nil || locale == language.Und {
			return fmt.Errorf("invalid catalog locale %q", name)
		}
		data, err := fs.ReadFile(source, name)
		if err != nil {
			return fmt.Errorf("read translation catalog %q: %w", name, err)
		}
		file, err := goi18n.ParseMessageFileBytes(data, name, nil)
		if err != nil {
			return fmt.Errorf("parse translation catalog %q: %w", name, err)
		}
		if t.bundles[locale] == nil {
			t.bundles[locale] = goi18n.NewBundle(locale)
		}
		if err := t.bundles[locale].AddMessages(locale, file.Messages...); err != nil {
			return fmt.Errorf("load translation catalog %q: %w", name, err)
		}
		if t.messages[locale] == nil {
			t.messages[locale] = make(map[string]bool)
		}
		parser := &i18ntemplate.TextParser{Option: "missingkey=error"}
		for _, message := range file.Messages {
			if message.ID == "" {
				return fmt.Errorf("empty message ID in %q", name)
			}
			for _, text := range []string{message.Zero, message.One, message.Two, message.Few, message.Many, message.Other} {
				if _, err := parser.Parse(text, message.LeftDelim, message.RightDelim); err != nil {
					return fmt.Errorf("parse translation %q in %q: %w", message.ID, name, err)
				}
			}
			t.messages[locale][message.ID] = true
		}
		return nil
	})
}

// Default returns the shared built-in translator, or a shipped-catalog startup error.
func Default() (*Translator, error) { return defaultTranslator() }

// Translate renders a message in the context locale, configured default, or English.
// Missing keys and invalid template data return errors without partial output.
func (t *Translator) Translate(ctx context.Context, message Message) (string, error) {
	locale := t.Match(Locale(ctx).String(), "")
	for _, candidate := range []language.Tag{locale, t.defaultLocale, language.English} {
		if !t.messages[candidate][message.ID] {
			continue
		}
		config := &goi18n.LocalizeConfig{MessageID: message.ID, PluralCount: message.PluralCount, TemplateParser: &i18ntemplate.TextParser{Option: "missingkey=error"}}
		if message.Data != nil {
			config.TemplateData = message.Data
		}
		text, err := goi18n.NewLocalizer(t.bundles[candidate], candidate.String()).Localize(config)
		if err != nil {
			return "", fmt.Errorf("translate %q: %w", message.ID, err)
		}
		return text, nil
	}
	return "", fmt.Errorf("%w: %s", ErrMessageNotFound, message.ID)
}
