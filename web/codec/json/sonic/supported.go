//go:build (amd64 || arm64) && (linux || darwin || windows) && !go1.28

package sonic

import (
	"io"

	sonicjson "github.com/bytedance/sonic"
	jsoncodec "github.com/go-hypercube/go-hypercube/web/codec/json"
)

// codec delegates to Sonic's immutable standard-library-compatible configuration.
type codec struct {
	// api captures the immutable configuration selected when New is called.
	api sonicjson.API
}

// New returns a concurrency-safe Sonic codec with standard-library-compatible
// settings, or ErrUnsupported if upstream selected its fallback implementation.
func New() (jsoncodec.Codec, error) {
	if sonicjson.APIKind != sonicjson.UseSonicJSON {
		return nil, ErrUnsupported
	}
	return codec{api: sonicjson.ConfigStd}, nil
}

// Marshal encodes value without a trailing newline.
func (c codec) Marshal(value any) ([]byte, error) { return c.api.Marshal(value) }

// Unmarshal decodes a complete JSON value into dst.
func (c codec) Unmarshal(data []byte, dst any) error { return c.api.Unmarshal(data, dst) }

// MarshalIndent encodes value with the given indentation and line prefix.
func (c codec) MarshalIndent(value any, prefix, indent string) ([]byte, error) {
	return c.api.MarshalIndent(value, prefix, indent)
}

// NewEncoder creates an encoder owned by the caller.
func (c codec) NewEncoder(w io.Writer) jsoncodec.Encoder { return c.api.NewEncoder(w) }

// NewDecoder creates a decoder owned by the caller.
func (c codec) NewDecoder(r io.Reader) jsoncodec.Decoder { return c.api.NewDecoder(r) }
