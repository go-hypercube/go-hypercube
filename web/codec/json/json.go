// Package json defines the JSON codec contract used by web servers and renderers.
// Codecs must be safe for concurrent use; encoders and decoders are operation scoped.
package json

import "io"

// Codec encodes Go values and decodes JSON using encoding/json-compatible semantics.
// Implementations must preserve underlying reader and writer errors for errors.Is/As.
type Codec interface {
	// Marshal encodes value without a trailing newline.
	Marshal(any) ([]byte, error)
	// Unmarshal decodes one complete JSON value into the supplied pointer.
	Unmarshal([]byte, any) error
	// MarshalIndent encodes value with the chosen line prefix and indentation.
	MarshalIndent(value any, prefix, indent string) ([]byte, error)
	// NewEncoder creates an encoder for one operation; its state is not shared.
	NewEncoder(io.Writer) Encoder
	// NewDecoder creates a decoder for one operation; its state is not shared.
	NewDecoder(io.Reader) Decoder
}

// Encoder writes a JSON value followed by a newline. HTML escaping is enabled
// by default and can be disabled before encoding.
type Encoder interface {
	// Encode writes one JSON value followed by a newline.
	Encode(any) error
	// SetEscapeHTML controls escaping of &, <, and > in JSON strings.
	SetEscapeHTML(bool)
}

// Decoder reads successive JSON values. Unknown struct fields are allowed until
// DisallowUnknownFields is called; UseNumber preserves numbers decoded into any.
type Decoder interface {
	// Decode reads the next JSON value into the supplied pointer.
	Decode(any) error
	// UseNumber preserves numbers decoded into any as encoding/json.Number.
	UseNumber()
	// DisallowUnknownFields rejects object keys absent from the destination struct.
	DisallowUnknownFields()
}
