package storagetest

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/storage"
)

// uploadPart uploads a real signed part and retains the opaque ETag.
func uploadPart(t *testing.T, ctx context.Context, store storage.Store, upload storage.Upload, number int, body string) storage.CompletedPart {
	t.Helper()
	grant, err := store.SignPart(ctx, upload, number, storage.PartSignOptions{Expiry: time.Minute})
	must(t, err)
	response := transfer(t, grant, strings.NewReader(body), nil)
	etag := response.Header.Get("ETag")
	accepted(t, response)
	if etag == "" {
		t.Fatal("part response missing ETag")
	}
	return storage.CompletedPart{Number: number, ETag: etag}
}

// multipart catches premature publication, stale ETags, paging, and incomplete assembly.
func multipart(t *testing.T, ctx context.Context, store storage.Store, prefix string) {
	t.Helper()
	key := prefix + "multipart"
	cleanupKeys(t, store, key)
	upload, err := store.BeginMultipart(ctx, key, storage.PutOptions{ContentType: "text/plain", Metadata: map[string]string{"Owner": "alice"}})
	must(t, err)
	cleanupUpload(t, store, upload)
	first := strings.Repeat("a", int(storage.MinPartSize))
	parts := []storage.CompletedPart{uploadPart(t, ctx, store, upload, 1, first), uploadPart(t, ctx, store, upload, 2, "old")}
	page, err := store.ListParts(ctx, upload, storage.PartListOptions{Limit: 1})
	must(t, err)
	if len(page.Parts) != 1 || page.Parts[0].Number != 1 || page.Parts[0].Size != storage.MinPartSize || page.NextToken == "" {
		t.Fatalf("first part page %+v", page)
	}
	second, err := store.ListParts(ctx, upload, storage.PartListOptions{Limit: 1, Token: page.NextToken})
	must(t, err)
	if len(second.Parts) != 1 || second.Parts[0].Number != 2 || second.NextToken != "" {
		t.Fatalf("second part page %+v", second)
	}
	if _, err := store.Stat(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("parts visible before completion: %v", err)
	}
	if _, err := store.CompleteMultipart(ctx, upload, []storage.CompletedPart{parts[1], parts[0]}); !errors.Is(err, storage.ErrInvalidPart) {
		t.Fatalf("bad ordering: %v", err)
	}
	uploadPart(t, ctx, store, upload, 2, "tail")
	if _, err := store.CompleteMultipart(ctx, upload, parts); !errors.Is(err, storage.ErrInvalidPart) {
		t.Fatalf("stale ETag: %v", err)
	}
	// Resume exclusively from persisted ListParts validators, as a restarted client does.
	var resumed []storage.CompletedPart
	options := storage.PartListOptions{Limit: 1}
	for {
		page, err := store.ListParts(ctx, upload, options)
		must(t, err)
		for _, part := range page.Parts {
			resumed = append(resumed, storage.CompletedPart{Number: part.Number, ETag: part.ETag})
		}
		if page.NextToken == "" {
			break
		}
		if len(resumed) > 2 {
			t.Fatal("part pagination did not terminate")
		}
		options.Token = page.NextToken
	}
	parts = resumed
	info, err := store.CompleteMultipart(ctx, upload, parts)
	must(t, err)
	if info.Size != storage.MinPartSize+4 || info.Metadata["owner"] != "alice" || info.ContentType != "text/plain" {
		t.Fatalf("completed attributes %+v", info)
	}
	r, err := store.Open(ctx, key)
	must(t, err)
	defer func() { must(t, r.Close()) }()
	hash := sha256.New()
	_, err = io.Copy(hash, r)
	must(t, err)
	want := sha256.Sum256([]byte(first + "tail"))
	if string(hash.Sum(nil)) != string(want[:]) {
		t.Fatal("assembled multipart content differs")
	}
	if _, err := store.CompleteMultipart(ctx, upload, parts); !errors.Is(err, storage.ErrUploadNotFound) {
		t.Fatalf("repeat completion: %v", err)
	}
}

// abort catches stale signed links and aborts that accidentally delete old objects.
func abort(t *testing.T, ctx context.Context, store storage.Store, prefix string) {
	t.Helper()
	key := prefix + "abort"
	cleanupKeys(t, store, key)
	putFixture(t, ctx, store, key, "original")
	upload, err := store.BeginMultipart(ctx, key, storage.PutOptions{})
	must(t, err)
	cleanupUpload(t, store, upload)
	grant, err := store.SignPart(ctx, upload, 1, storage.PartSignOptions{Expiry: time.Minute})
	must(t, err)
	accepted(t, transfer(t, grant, strings.NewReader("partial"), nil))
	must(t, store.AbortMultipart(ctx, upload))
	must(t, store.AbortMultipart(ctx, upload))
	if _, err := store.ListParts(ctx, upload, storage.PartListOptions{}); !errors.Is(err, storage.ErrUploadNotFound) {
		t.Fatalf("aborted upload listed: %v", err)
	}
	response := transfer(t, grant, strings.NewReader("late"), nil)
	if response.StatusCode < 400 {
		t.Fatal("aborted upload accepted stale signed part")
	}
	if body, _ := readObject(t, ctx, store, key); body != "original" {
		t.Fatal("abort replaced the committed object")
	}
}
