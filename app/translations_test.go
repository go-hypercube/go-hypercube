package app

import (
	"context"
	"io/fs"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/stretchr/testify/require"
)

// translatedPlugin verifies that every catalog is available before registration begins.
type translatedPlugin struct {
	fakePlugin
	// catalogs supplies embedded-style plugin defaults.
	catalogs fs.FS
	// register checks the translator passed to the plugin.
	register func(*plugin.App)
}

// TranslationCatalogs supplies this plugin's immutable startup catalogs.
func (p *translatedPlugin) TranslationCatalogs() fs.FS { return p.catalogs }

// Register observes the application translator during initialization.
func (p *translatedPlugin) Register(_ context.Context, scope *plugin.App) (*plugin.Registration, error) {
	if p.register != nil {
		p.register(scope)
	}
	return &plugin.Registration{}, nil
}

// TestPluginCatalogSetup catches late collection, wrong precedence, and cross-application pollution.
func TestPluginCatalogSetup(t *testing.T) {
	base, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{"en.json": {Data: []byte(`{"plugin.override":"Application"}`)}}})
	require.NoError(t, err)
	a, _ := newMockApp(t, "", func(o *Options) { o.Translator = base })
	other, _ := newMockApp(t, "", func(o *Options) { o.Translator = base })
	t.Cleanup(func() {
		require.NoError(t, a.Shutdown(context.Background()))
		require.NoError(t, other.Shutdown(context.Background()))
	})
	check := func(scope *plugin.App) {
		for id, want := range map[string]string{"plugin.order": "Zulu", "plugin.override": "Application", "plugin.zulu": "Available"} {
			got, err := scope.Translator().Translate(t.Context(), i18n.Message{ID: id})
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
	}
	alpha := &translatedPlugin{fakePlugin: fakePlugin{name: "alpha", deps: []plugin.DependencyDesc{{ID: "zulu"}}}, catalogs: fstest.MapFS{"en.json": {Data: []byte(`{"plugin.order":"Alpha","plugin.override":"Plugin"}`)}}, register: check}
	zulu := &translatedPlugin{fakePlugin: fakePlugin{name: "zulu"}, catalogs: fstest.MapFS{"en.json": {Data: []byte(`{"plugin.order":"Zulu","plugin.zulu":"Available"}`)}}, register: check}
	require.NoError(t, a.UsePlugin(zulu, alpha))
	var readers sync.WaitGroup
	stop, started := make(chan struct{}), make(chan struct{})
	readers.Go(func() {
		close(started)
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = a.Translator().Translate(t.Context(), i18n.Message{ID: "web.not_found"})
			}
		}
	})
	var stopped sync.Once
	stopReaders := func() { stopped.Do(func() { close(stop) }); readers.Wait() }
	t.Cleanup(stopReaders)
	<-started
	err = a.Setup(t.Context())
	stopReaders()
	require.NoError(t, err)
	composed := a.Translator()
	require.NoError(t, a.Setup(t.Context()))
	require.Same(t, composed, a.Translator())
	require.NoError(t, other.Setup(t.Context()))
	require.Same(t, base, other.Translator())
	_, err = base.Translate(t.Context(), i18n.Message{ID: "plugin.order"})
	require.ErrorIs(t, err, i18n.ErrMessageNotFound)
}

// TestInvalidPluginCatalogFailsBeforeRegistration catches partially initialized applications.
func TestInvalidPluginCatalogFailsBeforeRegistration(t *testing.T) {
	a, _ := newMockApp(t, "")
	registered := false
	first := &translatedPlugin{fakePlugin: fakePlugin{name: "alpha"}, register: func(*plugin.App) { registered = true }}
	broken := &translatedPlugin{fakePlugin: fakePlugin{name: "broken"}, catalogs: fstest.MapFS{"en.json": {Data: []byte(`{"broken":"{{.Name"}`)}}}
	require.NoError(t, a.UsePlugin(first, broken))
	require.ErrorContains(t, a.Setup(t.Context()), "broken")
	require.False(t, registered)
	require.ErrorIs(t, a.Setup(t.Context()), ErrStartupFailed)
}
