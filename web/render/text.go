package render

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"

	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v3"
)

// Text writes a plain-text body without additional formatting.
type Text struct {
	// Body is the plain-text payload.
	Body string
}

// WriteHeaders supplies the plain-text content type.
func (Text) WriteHeaders(h http.Header) { contentType(h, "text/plain; charset=utf-8") }

// Render writes Body as UTF-8 text.
func (r Text) Render(w io.Writer) error { return writeEncoded(w, []byte(r.Body), nil) }

// HTML writes an already prepared HTML body without escaping it.
type HTML struct {
	// Body is trusted, already prepared HTML.
	Body string
}

// WriteHeaders supplies the HTML content type.
func (HTML) WriteHeaders(h http.Header) { contentType(h, "text/html; charset=utf-8") }

// Render writes Body unchanged. Use Template for escaped template execution.
func (r HTML) Render(w io.Writer) error { return writeEncoded(w, []byte(r.Body), nil) }

// Template executes Name from Template using Data. The template must be provided
// by the caller; web.Context.View supplies its request-specific template clone.
type Template struct {
	// Template is the parsed template set to execute.
	Template *template.Template
	// Name selects a template within the set.
	Name string
	// Data supplies the template execution value.
	Data any
}

// WriteHeaders supplies the HTML content type.
func (Template) WriteHeaders(h http.Header) { HTML{}.WriteHeaders(h) }

// Render buffers template execution, returning errors before any output is written.
func (r Template) Render(w io.Writer) error {
	if r.Template == nil {
		return errors.New("templates are not configured")
	}
	var buf bytes.Buffer
	if err := r.Template.ExecuteTemplate(&buf, r.Name, r.Data); err != nil {
		return fmt.Errorf("render view %q: %w", r.Name, err)
	}
	return writeEncoded(w, buf.Bytes(), nil)
}

// XML encodes Data using encoding/xml and its xml field tags.
type XML struct {
	// Data is the value to encode using xml field tags.
	Data any
}

// WriteHeaders supplies the XML content type.
func (XML) WriteHeaders(h http.Header) { contentType(h, "application/xml; charset=utf-8") }

// Render encodes Data completely before writing it.
func (r XML) Render(w io.Writer) error {
	b, err := xml.Marshal(r.Data)
	return writeEncoded(w, b, err)
}

// YAML encodes Data using yaml field tags.
type YAML struct {
	// Data is the value to encode using yaml field tags.
	Data any
}

// WriteHeaders supplies the YAML content type.
func (YAML) WriteHeaders(h http.Header) { contentType(h, "application/yaml; charset=utf-8") }

// Render encodes Data completely before writing it.
func (r YAML) Render(w io.Writer) error {
	b, err := yaml.Marshal(r.Data)
	return writeEncoded(w, b, err)
}

// TOML encodes Data using toml field tags.
type TOML struct {
	// Data is the value to encode using toml field tags.
	Data any
}

// WriteHeaders supplies the TOML content type.
func (TOML) WriteHeaders(h http.Header) { contentType(h, "application/toml; charset=utf-8") }

// Render encodes Data completely before writing it.
func (r TOML) Render(w io.Writer) error {
	b, err := toml.Marshal(r.Data)
	return writeEncoded(w, b, err)
}
