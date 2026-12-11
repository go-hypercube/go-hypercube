// Package storagetest provides behavioral conformance tests for storage drivers.
// Factories must supply reachable signed HTTP endpoints and own their resources.
package storagetest

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/storage"
)

// Factory creates a store for a subtest and registers its shutdown with t.Cleanup.
// Existing data may be present; the suite only changes its own random key prefixes.
type Factory func(t *testing.T) storage.Store

// Run tests every portable capability, including signed transfers and multipart.
func Run(t *testing.T, factory Factory) {
	t.Helper()
	for _, test := range []struct {
		// name identifies a behavioral contract.
		name string
		// run exercises that contract on a fresh factory result.
		run func(*testing.T, context.Context, storage.Store, string)
	}{
		{"objects", objects},
		{"pagination", pagination},
		{"failures", failures},
		{"signed", signed},
		{"multipart", multipart},
		{"abort", abort},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			test.run(t, ctx, factory(t), "storagetest/"+rand.Text()+"/")
		})
	}
}

// must fails a subtest at the call site when an operation unexpectedly fails.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// cleanupKeys removes only suite-owned keys while the factory is still alive.
func cleanupKeys(t *testing.T, store storage.Store, keys ...string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, key := range keys {
			if err := store.Delete(ctx, key); err != nil {
				t.Errorf("cleanup %q: %v", key, err)
			}
		}
	})
}

// cleanupUpload reclaims an incomplete upload even after the subtest context ends.
func cleanupUpload(t *testing.T, store storage.Store, upload storage.Upload) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := store.AbortMultipart(ctx, upload); err != nil {
			t.Errorf("abort cleanup: %v", err)
		}
	})
}

// readObject reads a small fixture and checks the opened version's attributes.
func readObject(t *testing.T, ctx context.Context, store storage.Store, key string) (string, storage.ObjectInfo) {
	t.Helper()
	r, err := store.Open(ctx, key)
	must(t, err)
	defer func() { must(t, r.Close()) }()
	body, err := io.ReadAll(r)
	must(t, err)
	return string(body), r.Info()
}

// transfer performs a real signed HTTP request and returns its response.
func transfer(t *testing.T, grant storage.SignedRequest, body io.Reader, change func(*http.Request)) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, grant.Method, grant.URL, body)
	must(t, err)
	req.Header = grant.Headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	if change != nil {
		change(req)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(req)
	must(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

// accepted checks transfer status and drains its response for connection reuse.
func accepted(t *testing.T, response *http.Response) {
	t.Helper()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		t.Fatalf("transfer status %d: %s", response.StatusCode, body)
	}
	_, err := io.Copy(io.Discard, response.Body)
	must(t, err)
	must(t, response.Body.Close())
}

// errSource identifies an injected failure after a partial upload.
var errSource = errors.New("storagetest: source failed")

// brokenReader exposes a non-EOF source failure.
type brokenReader struct{}

// Read always fails to test publication rollback and error preservation.
func (brokenReader) Read([]byte) (int, error) { return 0, errSource }

// sourceReader deliberately hides seeking/size methods and records ownership.
type sourceReader struct {
	// Reader supplies fixture bytes without size introspection.
	io.Reader
	// closed records an incorrect driver ownership transfer.
	closed bool
}

// Close records unexpected closure by a driver.
func (r *sourceReader) Close() error { r.closed = true; return nil }

// cancelReader cancels an upload as it consumes a partial input.
type cancelReader struct {
	// cancel ends the operation during its first read.
	cancel context.CancelFunc
	// emitted ends the source normally after the first successful partial read.
	emitted bool
}

// Read cancels the context while supplying a successful source read. A driver
// must observe its context; simply propagating source errors cannot pass this test.
func (r *cancelReader) Read(p []byte) (int, error) {
	if r.emitted {
		return 0, io.EOF
	}
	r.emitted = true
	r.cancel()
	return copy(p, "partial"), nil
}

// putFixture stores a small file with explicit MIME attributes.
func putFixture(t *testing.T, ctx context.Context, store storage.Store, key, body string) storage.ObjectInfo {
	t.Helper()
	info, err := store.Put(ctx, key, strings.NewReader(body), storage.PutOptions{ContentType: "text/plain", Metadata: map[string]string{"Owner": "alice"}})
	must(t, err)
	return info
}
