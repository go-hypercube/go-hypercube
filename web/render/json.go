package render

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"unicode/utf16"

	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
	jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"
)

// ErrCodecRequired means a JSON renderer has no usable codec.
var ErrCodecRequired = errors.New("JSON renderer requires a codec")

// ErrInvalidCallback means a JSONP callback is not an ASCII identifier or dotted
// member path. Arbitrary JavaScript expressions are not accepted.
var ErrInvalidCallback = errors.New("invalid JSONP callback")

// callbackPattern accepts callback paths without executable JavaScript expressions.
var callbackPattern = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*(\.[A-Za-z_$][A-Za-z0-9_$]*)*$`)

// JSON encodes Data with Codec and a trailing newline. Codec must be provided;
// web.Context.JSON supplies the server's codec automatically.
type JSON struct {
	// Data is the Go value to encode.
	Data any
	// Codec supplies encoding without package-global selection.
	Codec jsoncodec.Codec
}

// WriteHeaders supplies the JSON content type.
func (JSON) WriteHeaders(h http.Header) { contentType(h, "application/json; charset=utf-8") }

// marshal checks the codec before encoding Data without a trailing newline.
func (r JSON) marshal() ([]byte, error) {
	if reflectutil.IsNil(r.Codec) {
		return nil, ErrCodecRequired
	}
	return r.Codec.Marshal(r.Data)
}

// Render encodes Data completely before writing it.
func (r JSON) Render(w io.Writer) error {
	b, err := r.marshal()
	return writeEncoded(w, append(b, '\n'), err)
}

// IndentedJSON encodes JSON using four-space indentation and a trailing newline.
type IndentedJSON JSON

// WriteHeaders supplies the JSON content type.
func (IndentedJSON) WriteHeaders(h http.Header) { JSON{}.WriteHeaders(h) }

// Render indents Data before writing, leaving w untouched on encoding failure.
func (r IndentedJSON) Render(w io.Writer) error {
	if reflectutil.IsNil(r.Codec) {
		return ErrCodecRequired
	}
	b, err := r.Codec.MarshalIndent(r.Data, "", "    ")
	return writeEncoded(w, append(b, '\n'), err)
}

// PureJSON disables HTML escaping. Use it for JSON responses that will not be
// embedded directly into an HTML page.
type PureJSON JSON

// WriteHeaders supplies the JSON content type.
func (PureJSON) WriteHeaders(h http.Header) { JSON{}.WriteHeaders(h) }

// Render buffers an encoder with HTML escaping disabled before writing.
func (r PureJSON) Render(w io.Writer) error {
	if reflectutil.IsNil(r.Codec) {
		return ErrCodecRequired
	}
	var buf bytes.Buffer
	encoder := r.Codec.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(r.Data)
	return writeEncoded(w, buf.Bytes(), err)
}

// ASCIIJSON encodes non-ASCII characters as JSON Unicode escapes, including
// surrogate pairs for code points outside the Basic Multilingual Plane.
type ASCIIJSON JSON

// WriteHeaders supplies the JSON content type.
func (ASCIIJSON) WriteHeaders(h http.Header) { JSON{}.WriteHeaders(h) }

// Render encodes and escapes Data before writing its ASCII representation.
func (r ASCIIJSON) Render(w io.Writer) error {
	b, err := JSON(r).marshal()
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, char := range string(b) {
		switch {
		case char <= 0x7f:
			buf.WriteByte(byte(char))
		case char <= 0xffff:
			buf.Write(fmt.Appendf(nil, `\u%04x`, char))
		default:
			high, low := utf16.EncodeRune(char)
			buf.Write(fmt.Appendf(nil, `\u%04x\u%04x`, high, low))
		}
	}
	buf.WriteByte('\n')
	return writeEncoded(w, buf.Bytes(), nil)
}

// JSONP wraps Data in an explicitly selected JavaScript callback. An empty
// Callback emits ordinary JSON; nonempty callbacks must match identifier paths.
type JSONP struct {
	// Data is the Go value to encode.
	Data any
	// Codec supplies JSON encoding.
	Codec jsoncodec.Codec
	// Callback is an identifier path, or empty for ordinary JSON.
	Callback string
}

// WriteHeaders supplies JavaScript's content type when a callback is provided.
func (r JSONP) WriteHeaders(h http.Header) {
	if r.Callback == "" {
		JSON{}.WriteHeaders(h)
		return
	}
	contentType(h, "application/javascript; charset=utf-8")
}

// Render validates the callback and encodes Data before writing any JavaScript.
func (r JSONP) Render(w io.Writer) error {
	if r.Callback == "" {
		return (JSON{Data: r.Data, Codec: r.Codec}).Render(w)
	}
	if !callbackPattern.MatchString(r.Callback) {
		return ErrInvalidCallback
	}
	b, err := (JSON{Data: r.Data, Codec: r.Codec}).marshal()
	if err != nil {
		return err
	}
	out := append([]byte(r.Callback+"("), b...)
	out = append(out, []byte(");\n")...)
	return writeEncoded(w, out, nil)
}
