package i18n_test

import (
	"testing"
	"testing/fstest"

	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/language"
)

// TestPluginDefaultsPreserveSnapshots catches reversed precedence and rereading mutable catalogs.
func TestPluginDefaultsPreserveSnapshots(t *testing.T) {
	application := fstest.MapFS{"app.en.json": {Data: []byte(`{"plugin.overridden":"Application"}`)}}
	base, err := i18n.New(i18n.Options{Catalogs: application})
	require.NoError(t, err)
	application["app.en.json"].Data = []byte(`{`)
	plugin := fstest.MapFS{
		"en.json": {Data: []byte(`{"web.not_found":"Plugin page","plugin.overridden":"Plugin","plugin.hello":"Hello {{.Name}}"}`)},
		"fr.json": {Data: []byte(`{"plugin.hello":"Bonjour {{.Name}}"}`)},
	}
	composed, err := base.WithDefaults(plugin)
	require.NoError(t, err)
	for _, tc := range []struct{ locale, id, want string }{
		{"en", "web.not_found", "Plugin page"},
		{"en", "plugin.overridden", "Application"},
		{"fr", "plugin.hello", "Bonjour Nidal"},
		{"ar", "plugin.hello", "Hello Nidal"},
	} {
		got, err := composed.Translate(i18n.WithLocale(t.Context(), language.Make(tc.locale)), i18n.Message{ID: tc.id, Data: map[string]any{"Name": "Nidal"}})
		require.NoError(t, err)
		require.Equal(t, tc.want, got)
	}
	_, err = base.Translate(t.Context(), i18n.Message{ID: "plugin.hello"})
	require.ErrorIs(t, err, i18n.ErrMessageNotFound)
	same, err := composed.WithDefaults(plugin)
	require.NoError(t, err)
	require.Same(t, composed, same)
	plugin["en.json"].Data = []byte(`{`)
	next, err := composed.WithDefaults(fstest.MapFS{"en.json": {Data: []byte(`{"plugin.next":"Next"}`)}})
	require.NoError(t, err)
	got, err := next.Translate(t.Context(), i18n.Message{ID: "web.not_found"})
	require.NoError(t, err)
	require.Equal(t, "Plugin page", got)
}

// TestPluginDefaultValidationAndOrder catches invalid templates and nondeterministic overrides.
func TestPluginDefaultValidationAndOrder(t *testing.T) {
	base, err := i18n.Default()
	require.NoError(t, err)
	for _, body := range []string{`{`, `{"broken":"{{.Name"}`, `{"broken":{"other":"{{.Name"}}`} {
		_, err := base.WithDefaults(fstest.MapFS{"en.json": {Data: []byte(body)}})
		require.Error(t, err)
	}
	_, err = base.WithDefaults(fstest.MapFS{"bad!.json": {Data: []byte(`{"x":"x"}`)}})
	require.Error(t, err)
	composed, err := base.WithDefaults(
		fstest.MapFS{"en.json": {Data: []byte(`{"plugin.order":"First"}`)}},
		fstest.MapFS{"en.json": {Data: []byte(`{"plugin.order":"Last"}`)}},
	)
	require.NoError(t, err)
	got, err := composed.Translate(t.Context(), i18n.Message{ID: "plugin.order"})
	require.NoError(t, err)
	require.Equal(t, "Last", got)
	// Re-registering a plugin must not undo a later plugin's customization.
	repeated, err := composed.WithDefaults(fstest.MapFS{"en.json": {Data: []byte(`{"plugin.order":"First"}`)}})
	require.NoError(t, err)
	require.Same(t, composed, repeated)
}
