package web

import (
	"net/http"
	"strings"

	"github.com/go-hypercube/go-hypercube/i18n"
	"golang.org/x/text/language"
)

// T translates a catalog descriptor using this request's application and locale.
func (c *Context) T(message i18n.Message) (string, error) {
	if c.server != nil && c.server.application != nil {
		return c.server.application.Translator().Translate(c.Request.Context(), message)
	}
	return i18n.Translate(c.Request.Context(), message)
}

// Locale returns the request's selected catalog language.
func (c *Context) Locale() language.Tag {
	locale := i18n.Locale(c.Request.Context())
	if locale != language.Und {
		return locale
	}
	if c.server != nil && c.server.application != nil {
		return c.server.application.Translator().Match("", "")
	}
	return language.English
}

// localizeRequest selects a language once, before any application middleware or routing.
func (s *Server) localizeRequest(c *Context) {
	translator := s.application.Translator()
	locale, ok := translator.Supported(i18n.Locale(c.Request.Context()))
	if !ok {
		preferred := ""
		if s.config.LocaleResolver != nil {
			preferred = s.config.LocaleResolver(c.Request)
		}
		locale = translator.Match(preferred, strings.Join(c.Request.Header.Values("Accept-Language"), ","))
	}
	ctx := i18n.WithLocale(i18n.WithTranslator(c.Request.Context(), translator), locale)
	c.Request = c.Request.WithContext(ctx)
	c.Response.Header().Set("Content-Language", locale.String())
	addLanguageVary(c.Response.Header())
}

// addLanguageVary preserves existing cache variation, including wildcard headers.
func addLanguageVary(header http.Header) {
	for _, value := range header.Values("Vary") {
		for _, token := range strings.Split(value, ",") {
			if token = strings.TrimSpace(token); token == "*" || strings.EqualFold(token, "Accept-Language") {
				return
			}
		}
	}
	header.Add("Vary", "Accept-Language")
}

// shutdownRejector captures only the immutable translator, avoiding application hooks
// or dependencies after shutdown begins.
func (s *Server) shutdownRejector() http.Handler {
	translator := s.application.Translator()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		locale := translator.Match(i18n.Locale(r.Context()).String(), strings.Join(r.Header.Values("Accept-Language"), ","))
		message, err := translator.Translate(i18n.WithLocale(r.Context(), locale), i18n.Message{ID: "web.shutting_down"})
		if err != nil {
			message, locale = "Internal Server Error", language.English
		}
		w.Header().Set("Content-Language", locale.String())
		addLanguageVary(w.Header())
		http.Error(w, message, http.StatusServiceUnavailable)
	})
}
