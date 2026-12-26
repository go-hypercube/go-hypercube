package storagetest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/storage"
)

// signed tests real transfers including empty uploads and required header binding.
func signed(t *testing.T, ctx context.Context, store storage.Store, prefix string) {
	t.Helper()
	key, other := prefix+"signed", prefix+"signed-tampered"
	cleanupKeys(t, store, key, other)
	putFixture(t, ctx, store, other, "another existing object")
	for _, body := range []string{"", "abcdef"} {
		grant, err := store.SignPut(ctx, key, storage.PutSignOptions{Expiry: time.Minute, PutOptions: storage.PutOptions{ContentType: "text/plain", Metadata: map[string]string{"Owner": "alice"}}})
		must(t, err)
		accepted(t, transfer(t, grant, strings.NewReader(body), nil))
		if got, info := readObject(t, ctx, store, key); got != body || info.ContentType != "text/plain" || info.Metadata["owner"] != "alice" {
			t.Fatalf("signed roundtrip %q %+v", got, info)
		}
		bad := transfer(t, grant, strings.NewReader("wrong"), func(r *http.Request) { r.Header.Set("Content-Type", "application/json") })
		denied(t, bad)
		// GET is supported and the object exists, so a generic 404/405 cannot
		// masquerade as successful method binding.
		denied(t, transfer(t, grant, nil, func(r *http.Request) { r.Method = http.MethodGet }))
		if got, info := readObject(t, ctx, store, key); got != body || info.ContentType != "text/plain" || info.Metadata["owner"] != "alice" {
			t.Fatal("rejected signed request changed the object")
		}
	}
	grant, err := store.SignGet(ctx, key, storage.GetSignOptions{Expiry: time.Minute})
	must(t, err)
	response := transfer(t, grant, nil, func(r *http.Request) { r.Header.Set("Range", "bytes=1-3") })
	if response.StatusCode != http.StatusPartialContent {
		t.Fatalf("range status %d", response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	must(t, err)
	if string(body) != "bcd" {
		t.Fatalf("range body %q", body)
	}
	denied(t, transfer(t, grant, strings.NewReader("changed"), func(r *http.Request) { r.Method = http.MethodPut }))
	if got, _ := readObject(t, ctx, store, key); got != "abcdef" {
		t.Fatal("rejected signed request replaced the object")
	}
	otherGrant, err := store.SignGet(ctx, other, storage.GetSignOptions{Expiry: time.Minute})
	must(t, err)
	if grant.URL == otherGrant.URL {
		t.Fatal("distinct object grants have the same target")
	}
	otherURL, err := url.Parse(otherGrant.URL)
	must(t, err)
	denied(t, transfer(t, grant, nil, func(r *http.Request) {
		if r.URL.Path != otherURL.Path {
			// The alternate target exists and is readable with its own grant.
			r.URL.Path, r.URL.RawPath = otherURL.Path, otherURL.RawPath
			return
		}
		// Some local drivers carry the object key inside a signed query payload.
		// Corrupt a differing claim/signature on the same reachable endpoint.
		query := r.URL.Query()
		keys := make([]string, 0, len(query))
		for key := range query {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			value := query.Get(key)
			if value == "" || value == otherURL.Query().Get(key) {
				continue
			}
			index := len(value) / 2
			replacement := byte('a')
			if value[index] == replacement {
				replacement = 'b'
			}
			query.Set(key, value[:index]+string(replacement)+value[index+1:])
			r.URL.RawQuery = query.Encode()
			return
		}
		t.Fatal("distinct grants have no testable path or query difference")
	}))
	if _, err := store.SignGet(ctx, key, storage.GetSignOptions{}); !errors.Is(err, storage.ErrInvalidOptions) {
		t.Fatalf("unspecified expiry: %v", err)
	}
}

// denied accepts explicit bad-request or authorization rejections. Missing
// routes/objects, unsupported methods, and server failures do not satisfy it.
func denied(t *testing.T, response *http.Response) {
	t.Helper()
	if response.StatusCode != http.StatusBadRequest && response.StatusCode != http.StatusForbidden && response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("altered grant status %d, want 400, 401 or 403", response.StatusCode)
	}
}
