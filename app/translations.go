package app

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/go-hypercube/go-hypercube/plugin"
)

// initTranslations validates every plugin catalog before registration and
// atomically publishes the final immutable application translator.
func (app *App) initTranslations(ctx context.Context) error {
	plugins := slices.Clone(app.plugins)
	slices.SortFunc(plugins, func(a, b plugin.Plugin) int { return strings.Compare(a.Name(), b.Name()) })
	translator := app.Translator()
	for _, p := range plugins {
		if err := ctx.Err(); err != nil {
			return err
		}
		provider, ok := p.(plugin.TranslationProvider)
		if !ok {
			continue
		}
		var err error
		translator, err = translator.WithDefaults(provider.TranslationCatalogs())
		if err != nil {
			return fmt.Errorf("translation catalogs for plugin %q: %w", p.Name(), err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	app.translator.Store(translator)
	return nil
}
