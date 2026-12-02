package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
	"github.com/go-hypercube/go-hypercube/web/render"
	"google.golang.org/protobuf/proto"
)

// Render supplies representation headers and renders a response with status.
// The status is committed on the first write or successful empty render. Built-in
// finite renderers encode before writing, so encoding failures leave the response
// available for error rendering. Errors after a write cannot replace the response.
// HEAD and bodyless statuses send headers without executing the renderer.
func (c *Context) Render(status int, r render.Renderer) error {
	if reflectutil.IsNil(r) {
		return errors.New("response renderer is required")
	}
	if status < 100 || status > 999 {
		return fmt.Errorf("invalid response status %d", status)
	}
	r.WriteHeaders(c.Response.Header())
	if status < 200 || status == http.StatusNoContent || status == http.StatusResetContent || status == http.StatusNotModified {
		if status != http.StatusNotModified {
			c.Response.Header().Del("Content-Length")
		}
		c.Response.WriteHeader(status)
		return nil
	}
	if c.Request.Method == http.MethodHead {
		c.Response.WriteHeader(status)
		return nil
	}
	w := &renderWriter{response: c.Response, status: status}
	if err := r.Render(w); err != nil {
		return fmt.Errorf("render response: %w", err)
	}
	w.commit()
	return nil
}

// renderWriter delays the chosen status until payload encoding reaches its first
// write. It delegates to the existing response/session wrappers without replacing them.
type renderWriter struct {
	// response retains the active response and session middleware wrappers.
	response http.ResponseWriter
	// status is committed immediately before the first payload write.
	status int
	// started prevents duplicate status commits.
	started bool
}

// commit sends the requested status at most once, including for empty responses.
func (w *renderWriter) commit() {
	if !w.started {
		w.started = true
		w.response.WriteHeader(w.status)
	}
}

// Write commits the response and forwards bytes through the active middleware writer.
func (w *renderWriter) Write(b []byte) (int, error) {
	w.commit()
	return w.response.Write(b)
}

// JSON uses the server's codec to encode value and a trailing newline before
// writing. HEAD sends headers only; encoding failures leave the response unwritten.
func (c *Context) JSON(status int, value any) error {
	return c.Render(status, render.JSON{Data: value, Codec: c.server.config.JSONCodec})
}

// IndentedJSON writes JSON with four-space indentation using the server's codec.
func (c *Context) IndentedJSON(status int, value any) error {
	return c.Render(status, render.IndentedJSON{Data: value, Codec: c.server.config.JSONCodec})
}

// PureJSON writes JSON with HTML escaping disabled. Do not embed it directly in HTML.
func (c *Context) PureJSON(status int, value any) error {
	return c.Render(status, render.PureJSON{Data: value, Codec: c.server.config.JSONCodec})
}

// ASCIIJSON writes JSON using Unicode escapes for non-ASCII characters.
func (c *Context) ASCIIJSON(status int, value any) error {
	return c.Render(status, render.ASCIIJSON{Data: value, Codec: c.server.config.JSONCodec})
}

// JSONP writes JSON wrapped in an explicit callback identifier or dotted member
// path. An empty callback emits JSON; invalid callbacks return render.ErrInvalidCallback.
func (c *Context) JSONP(status int, callback string, value any) error {
	return c.Render(status, render.JSONP{Data: value, Codec: c.server.config.JSONCodec, Callback: callback})
}

// HTML writes prepared HTML without escaping it. Use View for template rendering.
func (c *Context) HTML(status int, body string) error {
	return c.Render(status, render.HTML{Body: body})
}

// Text writes a UTF-8 plain-text response.
func (c *Context) Text(status int, body string) error {
	return c.Render(status, render.Text{Body: body})
}

// NoContent writes a 204 response without a body.
func (c *Context) NoContent() error { return c.Render(http.StatusNoContent, render.Data{}) }

// XML writes value encoded using xml field tags.
func (c *Context) XML(status int, value any) error { return c.Render(status, render.XML{Data: value}) }

// YAML writes value encoded using yaml field tags.
func (c *Context) YAML(status int, value any) error {
	return c.Render(status, render.YAML{Data: value})
}

// TOML writes value encoded using toml field tags.
func (c *Context) TOML(status int, value any) error {
	return c.Render(status, render.TOML{Data: value})
}

// Protobuf writes a generated Protocol Buffers message.
func (c *Context) Protobuf(status int, value proto.Message) error {
	return c.Render(status, render.Protobuf{Data: value})
}

// MsgPack writes value encoded using codec field tags.
func (c *Context) MsgPack(status int, value any) error {
	return c.Render(status, render.MsgPack{Data: value})
}

// BSON writes a BSON document using bson field tags.
func (c *Context) BSON(status int, value any) error {
	return c.Render(status, render.BSON{Data: value})
}

// Data writes prepared bytes with the declared content type.
func (c *Context) Data(status int, contentType string, data []byte) error {
	return c.Render(status, render.Data{ContentType: contentType, Data: data})
}

// PDF serves existing PDF bytes without generating or validating the document.
func (c *Context) PDF(status int, data []byte) error { return c.Render(status, render.PDF{Data: data}) }

// DataFromReader streams reader synchronously. A contentLength of -1 means
// unknown; use it when middleware changes the payload size. The caller owns closing
// the reader and making blocking reads honor Request.Context(). HEAD never reads it.
func (c *Context) DataFromReader(status int, contentLength int64, contentType string, reader io.Reader, headers map[string]string) error {
	return c.Render(status, render.Reader{ContentType: contentType, ContentLength: contentLength, Reader: reader, Headers: headers})
}
