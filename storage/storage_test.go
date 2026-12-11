package storage_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/storage"
)

// managerStore supplies an identity for registration without exercising a backend.
type managerStore struct {
	// Store supplies the method set; manager registration never calls its methods.
	storage.Store
}

// TestManagerSnapshotsTypedRegistrations catches mutable registrations and implicit fallback.
func TestManagerSnapshotsTypedRegistrations(t *testing.T) {
	uploads := storage.NewDiskKey("uploads")
	want := &managerStore{}
	bindings := map[storage.DiskKey]storage.Store{uploads: want}
	m, err := storage.NewManager(bindings)
	if err != nil {
		t.Fatal(err)
	}
	delete(bindings, uploads)
	got, err := m.Disk(storage.NewDiskKey("uploads"))
	if err != nil || got != want {
		t.Fatalf("Disk = %v, %v", got, err)
	}
	if _, err := m.Disk(storage.NewDiskKey("missing")); !errors.Is(err, storage.ErrDiskNotFound) {
		t.Fatal(err)
	}
	var typedNil *managerStore
	for _, registrations := range []map[storage.DiskKey]storage.Store{
		{storage.DiskKey{}: want}, {storage.NewDiskKey(" "): want}, {uploads: nil}, {uploads: typedNil},
	} {
		if _, err := storage.NewManager(registrations); !errors.Is(err, storage.ErrInvalidOptions) {
			t.Fatalf("NewManager = %v", err)
		}
	}
	empty, err := storage.NewManager(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := empty.Disk(uploads); !errors.Is(err, storage.ErrDiskNotFound) {
		t.Fatal(err)
	}
}

// TestPortableKeys catches traversal and platform-dependent key acceptance.
func TestPortableKeys(t *testing.T) {
	for _, key := range []string{"a", "a/b", "ملفات/صورة.png", "dots.../a b"} {
		if err := storage.ValidateKey(key); err != nil {
			t.Fatalf("%q: %v", key, err)
		}
	}
	for _, key := range []string{"", "/a", "a/", "a//b", "a/../b", "./a", "a\\b", "a\x00b", "a\nb", string([]byte{255}), strings.Repeat("a", 1025)} {
		if err := storage.ValidateKey(key); !errors.Is(err, storage.ErrInvalidKey) {
			t.Fatalf("%q: %v", key, err)
		}
	}
}

// TestMetadataNormalization catches aliases and mutation through caller-owned maps.
func TestMetadataNormalization(t *testing.T) {
	input := storage.PutOptions{Metadata: map[string]string{"Owner": "alice"}}
	normalized, err := input.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	input.Metadata["Owner"] = "bob"
	if normalized.ContentType != "application/octet-stream" || normalized.Metadata["owner"] != "alice" {
		t.Fatal(normalized)
	}
	for _, options := range []storage.PutOptions{
		{Metadata: map[string]string{"Owner": "a", "owner": "b"}},
		{Metadata: map[string]string{"bad key": "a"}},
		{Metadata: map[string]string{"key": "a\rb"}},
		{Metadata: map[string]string{"key": " leading"}},
		{Metadata: map[string]string{"key": "trailing "}},
		{Metadata: map[string]string{"key": strings.Repeat("x", 2049)}},
		{ContentType: "text/plain\r\nx: y"},
		{ContentType: "text/plain; note=\"a\x00b\""},
		{ContentType: "text/plain; note=\"a\x1fb\""},
		{ContentType: "text/plain; note=\"a\x7fb\""},
		{ContentType: " text/plain "},
		{ContentType: "text/plain; note=\"\xff\""},
		{ContentType: "inline"},
		{ContentType: "text"},
	} {
		if _, err := options.Normalize(); !errors.Is(err, storage.ErrInvalidOptions) {
			t.Errorf("Normalize(%+v): %v", options, err)
		}
	}
}

// TestPaginationAndMultipartValidation catches invalid boundary inputs before I/O.
func TestPaginationAndMultipartValidation(t *testing.T) {
	o, err := (storage.ListOptions{}).Normalize()
	if err != nil || o.Limit != 100 {
		t.Fatalf("%+v %v", o, err)
	}
	if _, err := (storage.ListOptions{Limit: 1001}).Normalize(); !errors.Is(err, storage.ErrInvalidOptions) {
		t.Fatal(err)
	}
	for _, expiry := range []time.Duration{0, -time.Second, time.Millisecond, 8 * 24 * time.Hour} {
		if err := storage.ValidateExpiry(expiry); !errors.Is(err, storage.ErrInvalidOptions) {
			t.Fatal(err)
		}
	}
	if err := storage.ValidateExpiry(15 * time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := storage.ValidateCompletedParts([]storage.CompletedPart{{Number: 1, ETag: "one"}, {Number: 2, ETag: "two"}}); err != nil {
		t.Fatal(err)
	}
	for _, parts := range [][]storage.CompletedPart{nil, {{Number: 2, ETag: "two"}}, {{Number: 1}}, {{Number: 1, ETag: "x"}, {Number: 1, ETag: "x"}}} {
		if err := storage.ValidateCompletedParts(parts); !errors.Is(err, storage.ErrInvalidPart) {
			t.Fatal(err)
		}
	}
}
