// Package gojson adapts github.com/goccy/go-json to Hypercube's JSON codec contract.
package gojson

import (
	"io"

	jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"
	"github.com/goccy/go-json"
)

// codec delegates to go-json without maintaining mutable request state.
type codec struct{}

// New returns a concurrency-safe go-json codec with standard-library defaults.
func New() jsoncodec.Codec { return codec{} }

// Marshal encodes value without a trailing newline.
func (codec) Marshal(value any) ([]byte, error) { return json.Marshal(value) }

// Unmarshal decodes a complete JSON value into dst.
func (codec) Unmarshal(data []byte, dst any) error { return json.Unmarshal(data, dst) }

// MarshalIndent encodes value with the given indentation and line prefix.
func (codec) MarshalIndent(value any, prefix, indent string) ([]byte, error) {
	return json.MarshalIndent(value, prefix, indent)
}

// NewEncoder creates an encoder owned by the caller.
func (codec) NewEncoder(w io.Writer) jsoncodec.Encoder { return json.NewEncoder(w) }

// NewDecoder creates a decoder owned by the caller.
func (codec) NewDecoder(r io.Reader) jsoncodec.Decoder { return json.NewDecoder(r) }
