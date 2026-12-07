package i18n

import (
	"encoding/json"
	"regexp"
	"slices"
	"testing"
	"testing/fstest"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/language"
)

// TestEveryBuiltinMessageIsOverridable verifies that no framework namespace bypasses application catalogs.
func TestEveryBuiltinMessageIsOverridable(t *testing.T) {
	fixtures := fstest.MapFS{}
	byLanguage := map[string][]*goi18n.Message{}
	for _, locale := range []string{"en", "ar"} {
		data, err := catalogs.ReadFile("locales/" + locale + ".json")
		require.NoError(t, err)
		file, err := goi18n.ParseMessageFileBytes(data, locale+".json", nil)
		require.NoError(t, err)
		byLanguage[locale] = file.Messages
		overrides := map[string]string{}
		for _, message := range file.Messages {
			overrides[message.ID] = "Override " + locale + " " + message.ID
		}
		data, err = json.Marshal(overrides)
		require.NoError(t, err)
		fixtures[locale+".json"] = &fstest.MapFile{Data: data}
	}
	translator, err := New(Options{Catalogs: fixtures})
	require.NoError(t, err)
	for locale, messages := range byLanguage {
		for _, message := range messages {
			got, err := translator.Translate(WithLocale(t.Context(), language.Make(locale)), Message{ID: message.ID})
			require.NoError(t, err)
			require.Equal(t, "Override "+locale+" "+message.ID, got)
		}
	}
}

// TestShippedCatalogsRenderWithMatchingPlaceholders catches missing Arabic entries and variable drift.
func TestShippedCatalogsRenderWithMatchingPlaceholders(t *testing.T) {
	placeholder := regexp.MustCompile(`\{\{\s*\.([A-Za-z]+)\s*\}\}`)
	keys := map[string][]string{}
	for _, locale := range []string{"en", "ar"} {
		data, err := catalogs.ReadFile("locales/" + locale + ".json")
		require.NoError(t, err)
		var entries map[string]string
		require.NoError(t, json.Unmarshal(data, &entries))
		for id, text := range entries {
			keys[locale] = append(keys[locale], id)
			var params []string
			for _, match := range placeholder.FindAllStringSubmatch(text, -1) {
				params = append(params, match[1])
			}
			slices.Sort(params)
			if locale == "en" {
				keys[id] = params
			} else {
				require.Equal(t, keys[id], params, id)
			}
			translator, err := Default()
			require.NoError(t, err)
			_, err = translator.Translate(WithLocale(t.Context(), language.Make(locale)), Message{ID: id, Data: map[string]any{"Field": "email", "Param": "3", "Code": "123456", "Provider": "Google", "Identifier": "me@example.com", "Kind": "browser"}})
			require.NoError(t, err, id)
		}
		slices.Sort(keys[locale])
	}
	require.Equal(t, keys["en"], keys["ar"])
}
