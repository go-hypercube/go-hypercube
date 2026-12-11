package storagetest

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/go-hypercube/go-hypercube/storage"
)

// objects tests streaming ownership, empty content, persistence attributes and copy.
func objects(t *testing.T, ctx context.Context, store storage.Store, prefix string) {
	t.Helper()
	key, nested, copied := prefix+"a", prefix+"a/b", prefix+"copy"
	cleanupKeys(t, store, key, nested, copied)
	source := &sourceReader{Reader: strings.NewReader("abcdef")}
	metadata := map[string]string{"Owner": "alice"}
	info, err := store.Put(ctx, key, source, storage.PutOptions{ContentType: "text/plain", Metadata: metadata})
	must(t, err)
	if source.closed || info.Size != 6 || info.Key != key {
		t.Fatalf("ownership/info: closed=%v info=%+v", source.closed, info)
	}
	metadata["Owner"] = "changed"
	info.Metadata["owner"] = "changed"
	body, got := readObject(t, ctx, store, key)
	if body != "abcdef" || got.Metadata["owner"] != "alice" || got.ContentType != "text/plain" || got.ETag == "" || got.LastModified.IsZero() {
		t.Fatalf("roundtrip body=%q info=%+v", body, got)
	}
	_, err = store.Put(ctx, nested, strings.NewReader(""), storage.PutOptions{})
	must(t, err)
	if empty, attrs := readObject(t, ctx, store, nested); empty != "" || attrs.Size != 0 {
		t.Fatal("empty nested object", attrs)
	}
	_, err = store.Copy(ctx, key, copied)
	must(t, err)
	if body, attrs := readObject(t, ctx, store, copied); body != "abcdef" || attrs.ContentType != "text/plain" || attrs.Metadata["owner"] != "alice" {
		t.Fatal("copy lost content/metadata", attrs)
	}
	_, err = store.Copy(ctx, copied, copied)
	must(t, err)
	old, err := store.Open(ctx, key)
	must(t, err)
	defer func() { must(t, old.Close()) }()
	putFixture(t, ctx, store, key, "replacement")
	oldBody, err := io.ReadAll(old)
	must(t, err)
	if string(oldBody) != "abcdef" {
		t.Fatalf("open reader changed: %q", oldBody)
	}
	must(t, store.Delete(ctx, key))
	must(t, store.Delete(ctx, key))
	if _, err := store.Stat(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("deleted Stat: %v", err)
	}
}

// pagination catches missing/repeated objects and token reuse across prefixes.
func pagination(t *testing.T, ctx context.Context, store storage.Store, prefix string) {
	t.Helper()
	keys := []string{prefix + "a", prefix + "b", prefix + "c"}
	cleanupKeys(t, store, keys...)
	for _, key := range keys {
		putFixture(t, ctx, store, key, "data")
	}
	var got []string
	options := storage.ListOptions{Prefix: prefix, Limit: 1}
	for pageNumber := 0; ; pageNumber++ {
		if pageNumber > 3 {
			t.Fatal("pagination did not terminate")
		}
		page, err := store.List(ctx, options)
		must(t, err)
		if len(page.Objects) > 1 {
			t.Fatal("page exceeded limit")
		}
		for _, object := range page.Objects {
			got = append(got, object.Key)
		}
		if page.NextToken == "" {
			break
		}
		if _, err := store.List(ctx, storage.ListOptions{Prefix: prefix + "other", Limit: 1, Token: page.NextToken}); !errors.Is(err, storage.ErrInvalidOptions) {
			t.Fatalf("cross-prefix token: %v", err)
		}
		options.Token = page.NextToken
	}
	if !reflect.DeepEqual(keys, got) {
		t.Fatalf("listing %v, want %v", got, keys)
	}
	if _, err := store.List(ctx, storage.ListOptions{Token: "invalid!"}); !errors.Is(err, storage.ErrInvalidOptions) {
		t.Fatalf("malformed token: %v", err)
	}
}

// failures catches partial publication, swallowed reader errors and ignored cancellation.
func failures(t *testing.T, ctx context.Context, store storage.Store, prefix string) {
	t.Helper()
	key := prefix + "stable"
	cleanupKeys(t, store, key)
	putFixture(t, ctx, store, key, "original")
	_, err := store.Put(ctx, key, io.MultiReader(strings.NewReader("partial"), brokenReader{}), storage.PutOptions{})
	if !errors.Is(err, errSource) {
		t.Fatalf("source failure not preserved: %v", err)
	}
	if body, _ := readObject(t, ctx, store, key); body != "original" {
		t.Fatalf("failed upload published: %q", body)
	}
	opCtx, cancel := context.WithCancel(ctx)
	_, err = store.Put(opCtx, key, &cancelReader{cancel: cancel}, storage.PutOptions{})
	cancel()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("midstream cancellation: %v", err)
	}
	if body, _ := readObject(t, ctx, store, key); body != "original" {
		t.Fatal("canceled upload published")
	}
	opCtx, cancel = context.WithCancel(ctx)
	cancel()
	if _, err := store.Open(opCtx, key); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Open: %v", err)
	}
	if _, err := store.Put(ctx, "../escape", strings.NewReader("x"), storage.PutOptions{}); !errors.Is(err, storage.ErrInvalidKey) {
		t.Fatalf("unsafe key: %v", err)
	}
	if _, err := store.Put(ctx, key, strings.NewReader("x"), storage.PutOptions{Metadata: map[string]string{"bad key": "x"}}); !errors.Is(err, storage.ErrInvalidOptions) {
		t.Fatalf("invalid metadata: %v", err)
	}
}
