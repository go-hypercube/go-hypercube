package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/go-hypercube/go-hypercube/observe"
	"github.com/go-hypercube/go-hypercube/web/render"
	"github.com/gorilla/csrf"
)

// HTTPError carries an HTTP error status and a message safe to show to clients.
// The default renderer replaces statuses outside 400–599 with a generic 500.
type HTTPError struct {
	// Status is the intended HTTP error status, between 400 and 599.
	Status int
	// Message is literal text safe to display when Localized is nil.
	Message string
	// Localized defers catalog lookup until the error is rendered.
	Localized *i18n.Message
}

// Error returns the client-facing message.
func (e *HTTPError) Error() string {
	if e.Localized != nil {
		return e.Localized.ID
	}
	return e.Message
}

// Abort creates an HTTPError for a handler to return. It does not write a response
// or stop execution; return the error to let the server render it.
func Abort(status int, message string) error { return &HTTPError{Status: status, Message: message} }

// AbortLocalized creates an HTTP error whose catalog message is translated when rendered.
func AbortLocalized(status int, message i18n.Message) error {
	return &HTTPError{Status: status, Localized: &message}
}

// Context provides request data, response helpers, and application services to a
// handler. It belongs to one handler invocation and must not be used after it returns.
// Use Request.Context() for work that should stop when the request is canceled.
type Context struct {
	// Request contains the current request, including middleware context and path changes.
	Request *http.Request
	// Response retains the framework's status and session-aware response writer.
	Response http.ResponseWriter
	// server owns application services and response policy.
	server *Server
	// writer records whether a final response has started.
	writer *responseWriter
	// api selects stateless JSON error defaults for the matched endpoint.
	api bool
	// session is attached only after browser session middleware runs.
	session *Session
	// sessionResponse carries callback requests to browser session persistence.
	sessionResponse *sessionRequestWriter
	// beforeRouting selects prefix-based error defaults before an endpoint is known.
	beforeRouting bool
}

// Resolve retrieves a service of type T from the application's container,
// optionally scoped by name. It panics if no matching binding exists.
func Resolve[T any](c *Context, name ...string) T {
	return app.Resolve[T](c.server.application, name...)
}

// Param returns a named route parameter, or an empty string if it is absent.
func (c *Context) Param(name string) string { return c.Request.PathValue(name) }

// Query returns the first query parameter with the given name, or an empty string.
func (c *Context) Query(name string) string { return c.Request.URL.Query().Get(name) }

// Session returns the browser session, or ErrSessionUnavailable on a stateless
// route. Update the session before writing or flushing a response.
func (c *Context) Session() (*Session, error) {
	if c.session == nil {
		return nil, ErrSessionUnavailable
	}
	return c.session, nil
}

// URL builds a relative URL for a named route, escaping path parameters and
// encoding query separately. Unknown names return an error wrapping ErrRouteNotFound.
func (c *Context) URL(name string, params map[string]string, query url.Values) (string, error) {
	return c.server.URL(name, params, query)
}

// Redirect writes a redirect to target. It returns an error without writing if
// status is outside 300–399. The caller is responsible for choosing a trusted target.
func (c *Context) Redirect(status int, target string) error {
	if status < 300 || status > 399 {
		return fmt.Errorf("invalid redirect status %d", status)
	}
	http.Redirect(c.Response, c.Request, target, status)
	return nil
}

// RedirectRoute redirects to a named route with status 303 (See Other).
// URL generation errors are returned before a response is written.
func (c *Context) RedirectRoute(name string, params map[string]string) error {
	target, err := c.URL(name, params, nil)
	if err != nil {
		return err
	}
	return c.Redirect(http.StatusSeeOther, target)
}

// CSRFToken returns the browser request's CSRF token, or an empty string when
// CSRF middleware is unavailable. Forms may send it as _token or X-CSRF-Token.
func (c *Context) CSRFToken() string { return csrf.Token(c.Request) }

// Bind decodes JSON or form data into dst, which must be a suitable pointer.
// JSON uses json field tags and must contain exactly one value; forms use schema
// tags and exclude _token and _method. Unknown fields are rejected.
// Malformed input returns an HTTPError with status 400, oversized input 413, and
// unsupported content types 415. Bind does not validate field values.
func (c *Context) Bind(dst any) error {
	kind, _, err := mime.ParseMediaType(c.Request.Header.Get("Content-Type"))
	if err != nil {
		return AbortLocalized(415, i18n.Message{ID: "web.unsupported_content_type"})
	}
	switch kind {
	case "application/json":
		decoder := c.server.config.JSONCodec.NewDecoder(c.Request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(dst); err != nil {
			return inputError(err)
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			if err == nil {
				return AbortLocalized(400, i18n.Message{ID: "web.expected_json_value"})
			}
			return inputError(err)
		}
	case "application/x-www-form-urlencoded", "multipart/form-data":
		if err := c.parseForm(); err != nil {
			return err
		}
		values := make(url.Values, len(c.Request.PostForm))
		for key, v := range c.Request.PostForm {
			if key != "_token" && key != "_method" {
				values[key] = v
			}
		}
		if err := c.server.decoder.Decode(dst, values); err != nil {
			return AbortLocalized(400, i18n.Message{ID: "web.invalid_form_data"})
		}
	default:
		return AbortLocalized(415, i18n.Message{ID: "web.unsupported_content_type"})
	}
	return nil
}

// inputError turns body parsing failures into client errors, preserving the
// distinction between oversized input (413) and malformed input (400).
func inputError(err error) error {
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		return AbortLocalized(413, i18n.Message{ID: "web.body_too_large"})
	}
	return AbortLocalized(400, i18n.Message{ID: "web.invalid_request_body"})
}

// parseForm parses URL-encoded or multipart fields, keeping up to 1 MiB of
// multipart file data in memory. Request cleanup removes temporary upload files.
func (c *Context) parseForm() error {
	kind, _, _ := mime.ParseMediaType(c.Request.Header.Get("Content-Type"))
	var err error
	if kind == "multipart/form-data" {
		err = c.Request.ParseMultipartForm(1 << 20)
		c.trackUploads()
	} else {
		err = c.Request.ParseForm()
	}
	if err != nil {
		return inputError(err)
	}
	return nil
}

// File opens the first uploaded file for name and returns its metadata.
// The caller must close the file before the handler returns. Temporary files
// remain available until the request and admitted native callbacks finish.
func (c *Context) File(name string) (multipart.File, *multipart.FileHeader, error) {
	if err := c.parseForm(); err != nil {
		return nil, nil, err
	}
	return c.Request.FormFile(name)
}

// BindAndValidate binds the request into dst, then validates it if binding succeeds.
func (c *Context) BindAndValidate(dst any) error {
	if err := c.Bind(dst); err != nil {
		return err
	}
	return c.Validate(dst)
}

// FlashInput copies only explicitly selected form fields; passwords and tokens
// must never be selected. Call before validation or writing a response.
func (c *Context) FlashInput(fields ...string) error {
	session, err := c.Session()
	if err != nil {
		return err
	}
	if err = c.parseForm(); err != nil {
		return err
	}
	values := map[string]string{}
	for _, key := range fields {
		values[key] = c.Request.PostForm.Get(key)
	}
	encoded, _ := json.Marshal(values)
	session.Flash("old", string(encoded))
	return nil
}

// View renders a named HTML template with data and request-specific helpers,
// then writes a 200 response. Templates must be configured with WithTemplates or
// Options.Templates. Rendering is buffered so errors do not write partial pages.
func (c *Context) View(name string, data any) (err error) {
	action := observation.BeginInstrumented(c.Request.Context(), c.server.application.Events(), c.server.application.Instrumentation(), observe.Operation{Component: "view", Name: name, Kind: observe.KindInternal}, "render", func(op event.Operation) any { return ViewEvent{Operation: op, Name: name} })
	original := c.Request
	c.Request = c.Request.WithContext(action.Context(c.Request.Context()))
	defer func() { c.Request = original }()
	defer action.End(c.Request.Context(), &err)
	if c.server.templates == nil {
		return fmt.Errorf("templates are not configured")
	}
	t, err := c.server.templates.Clone()
	if err != nil {
		return err
	}
	t = t.Funcs(c.viewFuncs())
	return c.Render(http.StatusOK, render.Template{Template: t, Name: name, Data: data})
}

// viewFuncs supplies route, CSRF, flash, old-input, and field-error template helpers.
func (c *Context) viewFuncs() template.FuncMap {
	return template.FuncMap{
		"t":      c.T,
		"locale": func() string { return c.Locale().String() },
		"dir":    func() string { return i18n.Direction(c.Locale()) },
		"route": func(name string, pairs ...string) (string, error) {
			if len(pairs)%2 != 0 {
				return "", errors.New("route expects parameter name/value pairs")
			}
			params := map[string]string{}
			for i := 0; i < len(pairs); i += 2 {
				params[pairs[i]] = pairs[i+1]
			}
			return c.URL(name, params, nil)
		},
		"csrfField": func() template.HTML { return csrf.TemplateField(c.Request) },
		"csrfToken": c.CSRFToken,
		"flash": func(key string) any {
			if c.session == nil {
				return nil
			}
			return c.session.Flashed(key)
		},
		"old": func(key string) string {
			if c.session == nil {
				return ""
			}
			var v map[string]string
			_ = json.Unmarshal([]byte(c.session.Flashed("old")), &v)
			return v[key]
		},
		"fieldErrors": func(key string) ([]string, error) {
			if c.session == nil {
				return nil, nil
			}
			var v map[string][]Violation
			if err := json.Unmarshal([]byte(c.session.Flashed("errors")), &v); err != nil {
				return nil, nil
			}
			fields, err := c.localizeViolations(map[string][]Violation{key: v[key]})
			if err != nil {
				return nil, err
			}
			var messages []string
			for _, issue := range fields[key] {
				messages = append(messages, issue.Message)
			}
			return messages, nil
		},
	}
}

// validationField selects the first usable json or schema tag name, falling back
// to the Go field name, so validation paths match request fields.
func validationField(f reflect.StructField) string {
	for _, tag := range []string{"json", "schema"} {
		if name := strings.Split(f.Tag.Get(tag), ",")[0]; name != "" && name != "-" {
			return name
		}
	}
	return f.Name
}
