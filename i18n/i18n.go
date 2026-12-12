// Package i18n translates catalog messages using immutable, application-scoped bundles.
package i18n

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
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
	// defaults retains frozen framework and plugin message definitions.
	defaults catalogSnapshot
	// defaultLayers records plugin snapshots so repeated registration is idempotent.
	defaultLayers []catalogSnapshot
	// overrides retains frozen application definitions, which always win.
	overrides catalogSnapshot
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
	defaults, err := readCatalogs(catalogs)
	if err != nil {
		return nil, err
	}
	overrides := catalogSnapshot{}
	if options.Catalogs != nil {
		overrides, err = readCatalogs(options.Catalogs)
		if err != nil {
			return nil, err
		}
	}
	return newTranslator(locale, defaults, overrides, []catalogSnapshot{defaults})
}

// newTranslator builds independent bundles from validated, immutable snapshots.
func newTranslator(locale language.Tag, defaults, overrides catalogSnapshot, layers []catalogSnapshot) (*Translator, error) {
	t := &Translator{defaults: defaults, defaultLayers: layers, overrides: overrides, bundles: make(map[language.Tag]*goi18n.Bundle), messages: make(map[language.Tag]map[string]bool), defaultLocale: locale}
	for _, layer := range []catalogSnapshot{defaults, overrides} {
		for tag, messages := range layer {
			if t.bundles[tag] == nil {
				t.bundles[tag] = goi18n.NewBundle(tag)
				t.messages[tag] = make(map[string]bool)
			}
			for id, message := range messages {
				if err := t.bundles[tag].AddMessages(tag, &message); err != nil {
					return nil, fmt.Errorf("load translation %q: %w", id, err)
				}
				t.messages[tag][id] = true
			}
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
