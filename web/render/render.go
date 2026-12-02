// Package render provides response representations independent of server state.
// Finite renderers encode before their first write; Reader streams synchronously.
package render

import (
	"io"
	"net/http"
)

// Renderer prepares representation headers and writes a payload. WriteHeaders
// must not consume input or encode data: web skips Render for HEAD and bodyless
// statuses. Custom renderers should encode before writing if errors must leave
// the response uncommitted. Instances containing mutable data are caller-owned.
type Renderer interface {
	// WriteHeaders supplies representation metadata without consuming its payload.
	WriteHeaders(http.Header)
	// Render encodes and writes the body, returning encoding or I/O failures.
	Render(io.Writer) error
}

// contentType supplies a default without overriding an explicitly chosen type.
func contentType(h http.Header, value string) {
	if value != "" && h.Get("Content-Type") == "" {
		h.Set("Content-Type", value)
	}
}

// writeEncoded writes a complete encoded representation or returns its encoding
// error without writing. Short writes are reported even for nonconforming writers.
func writeEncoded(w io.Writer, data []byte, err error) error {
	if err != nil {
		return err
	}
	n, err := w.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}
