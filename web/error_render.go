package web

import (
	"encoding/json"
	"errors"
	"html/template"
	"net/http"

	"github.com/go-hypercube/go-hypercube/i18n"
	"golang.org/x/text/language"
)

// renderDefaultError translates safe error descriptors and buffers their output.
// Translation failures use independent English text, never the broken override.
func (s *Server) renderDefaultError(c *Context, err error) {
	status := http.StatusInternalServerError
	descriptor := &i18n.Message{ID: "web.internal_server_error"}
	message := ""
	var fields map[string][]FieldError
	var he *HTTPError
	var ve *ValidationError
	if errors.As(err, &he) && he.Status >= 400 && he.Status <= 599 {
		status, message, descriptor = he.Status, he.Message, he.Localized
	}
	if errors.As(err, &ve) {
		status, descriptor = http.StatusUnprocessableEntity, &i18n.Message{ID: "validation.failed"}
		if !c.api && c.session != nil {
			encoded, encodeErr := json.Marshal(ve.Fields)
			if encodeErr == nil {
				c.session.Flash("errors", string(encoded))
				if writeErr := c.Redirect(http.StatusSeeOther, safeBack(c.Request)); writeErr != nil {
					c.Logger().ErrorContext(c.Request.Context(), "write redirect", "error", writeErr)
				}
				return
			}
			err = encodeErr
		} else {
			fields, err = c.localizeViolations(ve.Fields)
		}
	} else {
		err = nil
	}
	if err == nil && descriptor != nil {
		message, err = c.T(*descriptor)
	}
	locale := c.Locale()
	c.Response.Header().Set("Content-Language", locale.String())
	addLanguageVary(c.Response.Header())
	if err != nil {
		c.Logger().ErrorContext(c.Request.Context(), "translate HTTP error", "error", err)
		status, message, fields, locale = http.StatusInternalServerError, "Internal Server Error", nil, language.English
		c.Response.Header().Set("Content-Language", "en")
	}
	var writeErr error
	if c.api {
		payload := map[string]any{"message": message}
		if fields != nil {
			payload["errors"] = fields
		}
		writeErr = c.JSON(status, payload)
	} else {
		text := template.HTMLEscapeString(message)
		writeErr = c.HTML(status, `<!doctype html><html lang="`+locale.String()+`" dir="`+i18n.Direction(locale)+`"><head><title>`+text+`</title></head><body><h1>`+text+`</h1></body></html>`)
	}
	if writeErr != nil {
		c.Logger().ErrorContext(c.Request.Context(), "write HTTP error", "error", writeErr)
		if c.writer.status.Load() == 0 {
			fallback, translationErr := c.T(i18n.Message{ID: "web.internal_server_error"})
			c.Response.Header().Set("Content-Language", c.Locale().String())
			if translationErr != nil {
				fallback = "Internal Server Error"
				c.Response.Header().Set("Content-Language", "en")
			}
			c.Response.Header().Set("Content-Type", "text/plain; charset=utf-8")
			if fallbackErr := c.Text(http.StatusInternalServerError, fallback); fallbackErr != nil {
				c.Logger().ErrorContext(c.Request.Context(), "write fallback HTTP error", "error", fallbackErr)
			}
		}
	}
}
