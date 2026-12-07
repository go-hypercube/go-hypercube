package i18n_test

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/language"
)

// TestApplicationOverridesAndFallback catches reversed catalog precedence and lost default messages.
func TestApplicationOverridesAndFallback(t *testing.T) {
	translator, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{
		"app.en.json": {Data: []byte(`{"web.not_found":"Our missing page","app.hello":"Hello {{.Name}}"}`)},
		"app.ar.json": {Data: []byte(`{"web.not_found":"صفحتنا غير موجودة"}`)},
	}})
	require.NoError(t, err)
	for _, tc := range []struct{ locale, id, want string }{
		{"en", "web.not_found", "Our missing page"},
		{"ar", "web.not_found", "صفحتنا غير موجودة"},
		{"ar", "app.hello", "Hello Nidal"},
		{"en", "web.internal_server_error", "Internal Server Error"},
	} {
		t.Run(tc.locale+"/"+tc.id, func(t *testing.T) {
			got, err := translator.Translate(i18n.WithLocale(t.Context(), language.Make(tc.locale)), i18n.Message{ID: tc.id, Data: map[string]any{"Name": "Nidal"}})
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
	arabicDefault, err := i18n.New(i18n.Options{DefaultLocale: language.Arabic})
	require.NoError(t, err)
	got, err := arabicDefault.Translate(t.Context(), i18n.Message{ID: "web.not_found"})
	require.NoError(t, err)
	require.Equal(t, "غير موجود", got)
	_, err = translator.Translate(t.Context(), i18n.Message{ID: "missing"})
	require.ErrorIs(t, err, i18n.ErrMessageNotFound)
	_, err = translator.Translate(t.Context(), i18n.Message{ID: "app.hello"})
	require.Error(t, err)
}

// TestPluralDataReachesTranslator catches lost plural counts and template parameters.
func TestPluralDataReachesTranslator(t *testing.T) {
	translator, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{
		"app.en.json": {Data: []byte(`{"items":{"one":"one {{.Name}}","other":"{{.Count}} {{.Name}}"}}`)},
		"app.ar.json": {Data: []byte(`{"items":{"zero":"zero","one":"one","two":"two","few":"few","many":"many","other":"other"}}`)},
	}})
	require.NoError(t, err)
	for _, tc := range []struct {
		count int
		want  string
	}{{0, "zero"}, {1, "one"}, {2, "two"}, {3, "few"}, {11, "many"}, {100, "other"}} {
		got, err := translator.Translate(i18n.WithLocale(t.Context(), language.Arabic), i18n.Message{ID: "items", PluralCount: tc.count})
		require.NoError(t, err)
		require.Equal(t, tc.want, got)
	}
	got, err := translator.Translate(t.Context(), i18n.Message{ID: "items", PluralCount: 2, Data: map[string]any{"Count": 2, "Name": "cats"}})
	require.NoError(t, err)
	require.Equal(t, "2 cats", got)
}

// TestCatalogValidation rejects invalid startup configuration before it reaches requests.
func TestCatalogValidation(t *testing.T) {
	for _, body := range []string{`{`, `{"broken":"{{.Name"}`, `{"broken":{"other":"{{.Name"}}`} {
		_, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{"app.en.json": {Data: []byte(body)}}})
		require.Error(t, err, body)
	}
	_, err := i18n.New(i18n.Options{DefaultLocale: language.French})
	require.Error(t, err)
	_, err = i18n.New(i18n.Options{Catalogs: fstest.MapFS{"app.bad_tag!.json": {Data: []byte(`{"hello":"Hello"}`)}}})
	require.Error(t, err)
}

// TestLocaleNegotiation catches unsupported overrides, quality weights and regional matching.
func TestLocaleNegotiation(t *testing.T) {
	translator, err := i18n.New(i18n.Options{})
	require.NoError(t, err)
	for _, tc := range []struct{ preferred, header, want string }{
		{"", "en;q=0.2, ar-SY;q=0.9", "ar"},
		{"ar-SY", "en", "ar"},
		{"fr", "ar", "ar"},
		{"bad!", "en", "en"},
		{"", "???", "en"},
		{"", "fr", "en"},
		{"", "ar;q=0, en;q=1", "en"},
		{"", "*;q=1, en;q=0", "ar"},
	} {
		require.Equal(t, tc.want, translator.Match(tc.preferred, tc.header).String())
	}
	ctx := i18n.WithTranslator(i18n.WithLocale(context.Background(), language.Arabic), translator)
	got, err := i18n.Translate(ctx, i18n.Message{ID: "web.not_found"})
	require.NoError(t, err)
	require.Equal(t, "غير موجود", got)
	require.Equal(t, "rtl", i18n.Direction(language.Arabic))
	require.Equal(t, "ltr", i18n.Direction(language.English))
}

// TestExactCatalogsDoNotRematchRegions catches generic languages silently using regional overrides.
func TestExactCatalogsDoNotRematchRegions(t *testing.T) {
	translator, err := i18n.New(i18n.Options{DefaultLocale: language.AmericanEnglish, Catalogs: fstest.MapFS{
		"en-US.json": {Data: []byte(`{"region":"US"}`)},
		"en.json":    {Data: []byte(`{"region":"generic English"}`)},
		"fr-FR.json": {Data: []byte(`{"region":"France"}`)},
		"fr.json":    {Data: []byte(`{"region":"generic French"}`)},
	}})
	require.NoError(t, err)
	for _, tc := range []struct{ locale, want string }{{"en", "generic English"}, {"en-US", "US"}, {"fr", "generic French"}, {"fr-FR", "France"}} {
		require.Equal(t, tc.locale, translator.Match(tc.locale, "").String())
		require.Equal(t, tc.locale, translator.Match("", tc.locale).String())
		text, err := translator.Translate(i18n.WithLocale(t.Context(), language.Make(tc.locale)), i18n.Message{ID: "region"})
		require.NoError(t, err)
		require.Equal(t, tc.want, text)
	}
}

// TestPluralCountWithoutNamedData catches typed nil maps suppressing the library's PluralCount variable.
func TestPluralCountWithoutNamedData(t *testing.T) {
	translator, err := i18n.New(i18n.Options{Catalogs: fstest.MapFS{"en.json": {Data: []byte(`{"items":{"one":"one item","other":"{{.PluralCount}} items"}}`)}}})
	require.NoError(t, err)
	text, err := translator.Translate(t.Context(), i18n.Message{ID: "items", PluralCount: 2})
	require.NoError(t, err)
	require.Equal(t, "2 items", text)
}
