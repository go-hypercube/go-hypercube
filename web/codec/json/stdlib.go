package json

import (
	"encoding/json"
	"io"
)

// Stdlib implements Codec using encoding/json. Its zero value is ready for use.
type Stdlib struct{}

var _ Codec = Stdlib{}

// Marshal encodes value without a trailing newline.
func (Stdlib) Marshal(value any) ([]byte, error) { return json.Marshal(value) }

// Unmarshal decodes a complete JSON value into dst.
func (Stdlib) Unmarshal(data []byte, dst any) error { return json.Unmarshal(data, dst) }

// MarshalIndent encodes value with the given indentation and line prefix.
func (Stdlib) MarshalIndent(value any, prefix, indent string) ([]byte, error) {
	return json.MarshalIndent(value, prefix, indent)
}

// NewEncoder creates an encoder owned by the caller.
func (Stdlib) NewEncoder(w io.Writer) Encoder { return json.NewEncoder(w) }

// NewDecoder creates a decoder owned by the caller.
func (Stdlib) NewDecoder(r io.Reader) Decoder { return json.NewDecoder(r) }
