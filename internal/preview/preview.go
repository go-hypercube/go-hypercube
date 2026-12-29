// Package preview captures bounded consumed content without owning streams.
package preview

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// Limit is the maximum individual diagnostic content preview.
const Limit = 8 << 10

// Buffer owns a synchronized prefix; overflowed content is omitted entirely.
type Buffer struct {
	// mu permits snapshots while native middleware still owns a callback.
	mu sync.Mutex
	// data contains at most Limit bytes.
	data []byte
	// overflow records omitted bytes without storing them.
	overflow bool
}

// Add retains only a bounded copy of bytes already consumed by application I/O.
func (b *Buffer) Add(p []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := min(len(p), Limit-len(b.data))
	b.data = append(b.data, p[:n]...)
	b.overflow = b.overflow || n < len(p)
}

// Text returns sanitized structured content, omitting malformed or oversized previews.
func (b *Buffer) Text(contentType string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.overflow {
		return "", true
	}
	return Sanitize(b.data, contentType)
}

// Secret identifies credential and known secret field names regardless of user policy.
func Secret(key string) bool {
	key = strings.ToLower(strings.NewReplacer("-", "", "_", "", ".", "").Replace(key))
	for _, part := range []string{"authorization", "cookie", "password", "passwd", "secret", "token", "apikey", "credential", "privatekey"} {
		if strings.Contains(key, part) {
			return true
		}
	}
	return false
}

// Sanitize parses complete structured content before removing known secret fields.
// Unstructured text remains the application's redactor's responsibility.
func Sanitize(data []byte, contentType string) (string, bool) {
	if len(data) > Limit {
		return "", true
	}
	if len(data) == 0 {
		return "", false
	}
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", true
	}
	switch {
	case media == "application/json" || strings.HasSuffix(media, "+json"):
		var v any
		decoder := json.NewDecoder(strings.NewReader(string(data)))
		decoder.UseNumber()
		if decoder.Decode(&v) != nil {
			return "", true
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			return "", true
		}
		if !clean(v, 0) {
			return "", true
		}
		out, err := json.Marshal(v)
		if err != nil || len(out) > Limit {
			return "", true
		}
		return string(out), false
	case media == "application/x-www-form-urlencoded":
		values, err := url.ParseQuery(string(data))
		if err != nil {
			return "", true
		}
		for k := range values {
			if Secret(k) {
				values.Del(k)
			}
		}
		return values.Encode(), false
	case media == "text/plain" || media == "text/html":
		return string(data), false
	default:
		return "", true
	}
}

// clean removes secret fields recursively and rejects deeply nested content.
func clean(v any, depth int) bool {
	if depth > 32 {
		return false
	}
	switch value := v.(type) {
	case map[string]any:
		for k, v := range value {
			if Secret(k) {
				delete(value, k)
			} else if !clean(v, depth+1) {
				return false
			}
		}
	case []any:
		for _, v := range value {
			if !clean(v, depth+1) {
				return false
			}
		}
	}
	return true
}

// Headers captures noncredential headers within one bounded preview.
func Headers(headers http.Header) (string, bool) {
	safe := make(map[string][]string)
	size := 0
	for k, values := range headers {
		if Secret(k) {
			continue
		}
		for _, v := range values {
			size += len(k) + len(v)
			if size > Limit {
				return "", true
			}
			safe[k] = append(safe[k], v)
		}
	}
	b, _ := json.Marshal(safe)
	if len(b) > Limit {
		return "", true
	}
	return string(b), false
}

// Body wraps an owned reader while leaving all reads and closure to its caller.
type Body struct {
	// ReadCloser is the original stream with unchanged ownership.
	io.ReadCloser
	// Buffer records bytes actually read.
	Buffer *Buffer
}

// Read delegates once and copies only bytes returned by the original reader.
func (b *Body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.Buffer.Add(p[:n])
	}
	return n, err
}
