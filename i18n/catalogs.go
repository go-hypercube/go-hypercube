package i18n

import (
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	i18ntemplate "github.com/nicksnyder/go-i18n/v2/i18n/template"
	"golang.org/x/text/language"
)

// catalogSnapshot owns value copies of validated messages, independent of source files.
type catalogSnapshot map[language.Tag]map[string]goi18n.Message

// WithDefaults returns a translator with additional plugin defaults. Sources are
// applied in order after existing defaults and before application overrides.
// Repeated identical sources are ignored, preserving later plugin customizations.
// Neither the receiver nor previously loaded files are mutated or reread. Nil
// sources are ignored. An unchanged result returns the receiver itself.
func (t *Translator) WithDefaults(sources ...fs.FS) (*Translator, error) {
	defaults := make(catalogSnapshot, len(t.defaults))
	for locale, messages := range t.defaults {
		defaults[locale] = maps.Clone(messages)
	}
	layers := slices.Clone(t.defaultLayers)
	for _, source := range sources {
		if source == nil {
			continue
		}
		catalog, err := readCatalogs(source)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(layers, func(layer catalogSnapshot) bool {
			return maps.EqualFunc(layer, catalog, maps.Equal[map[string]goi18n.Message, map[string]goi18n.Message])
		}) {
			continue
		}
		layers = append(layers, catalog)
		for locale, messages := range catalog {
			if defaults[locale] == nil {
				defaults[locale] = make(map[string]goi18n.Message)
			}
			maps.Copy(defaults[locale], messages)
		}
	}
	if len(layers) == len(t.defaultLayers) {
		return t, nil
	}
	return newTranslator(t.defaultLocale, defaults, t.overrides, layers)
}

// readCatalogs reads JSON files in lexical order and validates every template,
// including messages later overridden by another source.
func readCatalogs(source fs.FS) (catalogSnapshot, error) {
	catalog := catalogSnapshot{}
	err := fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, err error) error {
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
		if catalog[locale] == nil {
			catalog[locale] = make(map[string]goi18n.Message)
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
			catalog[locale][message.ID] = *message
		}
		return nil
	})
	return catalog, err
}
