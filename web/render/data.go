package render

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
)

// Data writes prepared bytes with an explicit content type.
type Data struct {
	// ContentType is the default response media type.
	ContentType string
	// Data is the prepared payload; it is not copied or modified.
	Data []byte
}

// WriteHeaders supplies the declared content type.
func (r Data) WriteHeaders(h http.Header) { contentType(h, r.ContentType) }

// Render writes Data unchanged.
func (r Data) Render(w io.Writer) error { return writeEncoded(w, r.Data, nil) }

// PDF serves existing PDF bytes. It does not generate or validate PDF documents.
type PDF struct {
	// Data contains the PDF document bytes.
	Data []byte
}

// WriteHeaders supplies the PDF content type.
func (PDF) WriteHeaders(h http.Header) { contentType(h, "application/pdf") }

// Render writes the supplied document unchanged.
func (r PDF) Render(w io.Writer) error { return writeEncoded(w, r.Data, nil) }

// Reader streams a payload synchronously without taking ownership of its reader.
// ContentLength -1 means unknown. Use an unknown length when response middleware
// changes the payload size. The caller owns closing and canceling blocking readers.
type Reader struct {
	// ContentType is the default response media type.
	ContentType string
	// ContentLength is the byte length, or -1 when unknown.
	ContentLength int64
	// Reader supplies payload bytes and remains owned by the caller.
	Reader io.Reader
	// Headers contains extra response headers and is never modified.
	Headers map[string]string
}

// WriteHeaders copies extra headers without modifying Headers and supplies the
// content type and known length, including when the response is HEAD.
func (r Reader) WriteHeaders(h http.Header) {
	for key, value := range r.Headers {
		h.Set(key, value)
	}
	contentType(h, r.ContentType)
	if r.ContentLength >= 0 {
		h.Set("Content-Length", strconv.FormatInt(r.ContentLength, 10))
	}
}

// Render copies the reader to w until EOF or an error. It does not close Reader
// or start a goroutine; readers must honor cancellation arranged by their owner.
func (r Reader) Render(w io.Writer) error {
	if reflectutil.IsNil(r.Reader) {
		return errors.New("response reader is required")
	}
	_, err := io.Copy(w, r.Reader)
	return err
}
