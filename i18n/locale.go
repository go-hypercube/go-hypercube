package i18n

import (
	"cmp"
	"slices"
	"strings"

	"golang.org/x/text/language"
)

// languagePreference retains zero-quality exclusions omitted by the language parser.
type languagePreference struct {
	// tag identifies a canonical language range.
	tag language.Tag
	// quality is the parsed HTTP preference weight.
	quality float32
	// wildcard permits any catalog except a more specifically excluded language.
	wildcard bool
}

// Supported prefers an exact loaded tag before matching dialects or related languages.
func (t *Translator) Supported(tag language.Tag) (language.Tag, bool) {
	if tag == language.Und {
		return language.Und, false
	}
	if len(t.messages[tag]) > 0 {
		return tag, true
	}
	_, index, confidence := t.matcher.Match(tag)
	return t.tags[index], confidence != language.No
}

// Match selects an explicit language, weighted HTTP preferences, or the default.
// Unsupported and malformed input never rejects a request.
func (t *Translator) Match(preferred, acceptLanguage string) language.Tag {
	if tag, err := language.Parse(preferred); err == nil {
		if matched, ok := t.Supported(tag); ok {
			return matched
		}
	}
	preferences, valid := parsePreferences(acceptLanguage)
	if !valid {
		return t.defaultLocale
	}
	for _, preference := range preferences {
		if preference.quality == 0 {
			continue
		}
		var allowed []language.Tag
		for _, tag := range t.tags {
			if !excludedLanguage(tag, preference, preferences) {
				allowed = append(allowed, tag)
			}
		}
		if len(allowed) == 0 {
			continue
		}
		if preference.wildcard {
			return allowed[0]
		}
		if slices.Contains(allowed, preference.tag) {
			return preference.tag
		}
		_, index, confidence := language.NewMatcher(allowed).Match(preference.tag)
		if confidence != language.No {
			return allowed[index]
		}
	}
	return t.defaultLocale
}

// parsePreferences delegates syntax and quality parsing to x/text while retaining exclusions.
func parsePreferences(header string) ([]languagePreference, bool) {
	if _, _, err := language.ParseAcceptLanguage(header); err != nil {
		return nil, false
	}
	var preferences []languagePreference
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		_, weights, err := language.ParseAcceptLanguage(part)
		if err != nil {
			return nil, false
		}
		name, _, _ := strings.Cut(part, ";")
		name = strings.TrimSpace(name)
		preference := languagePreference{wildcard: name == "*"}
		if len(weights) > 0 {
			preference.quality = weights[0]
		}
		if !preference.wildcard {
			preference.tag, err = language.Parse(name)
			if err != nil {
				return nil, false
			}
		}
		preferences = append(preferences, preference)
	}
	slices.SortStableFunc(preferences, func(a, b languagePreference) int { return cmp.Compare(b.quality, a.quality) })
	return preferences, true
}

// excludedLanguage honors zero-quality ranges unless a positive range is more specific.
func excludedLanguage(tag language.Tag, positive languagePreference, preferences []languagePreference) bool {
	for _, excluded := range preferences {
		if excluded.quality != 0 {
			continue
		}
		if excluded.wildcard {
			if positive.wildcard {
				return true
			}
			continue
		}
		candidate, denied := strings.ToLower(tag.String()), strings.ToLower(excluded.tag.String())
		if candidate != denied && !strings.HasPrefix(candidate, denied+"-") {
			continue
		}
		if positive.wildcard || strings.Count(denied, "-") >= strings.Count(positive.tag.String(), "-") {
			return true
		}
	}
	return false
}

// Direction returns the writing direction for a language's inferred script.
func Direction(locale language.Tag) string {
	script, _ := locale.Script()
	switch script.String() {
	case "Arab", "Hebr", "Syrc", "Thaa", "Nkoo", "Adlm", "Rohg", "Mand", "Samr", "Mend":
		return "rtl"
	default:
		return "ltr"
	}
}
