package inspect

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
)

// redactTest removes application secrets wherever the collector presents text.
func redactTest(_ context.Context, _ string, value string) (string, error) {
	return strings.ReplaceAll(value, "secret", "[redacted]"), nil
}

// TestCollectionMergesDetachedStages verifies redaction, correlation and bounded history.
func TestCollectionMergesDetachedStages(t *testing.T) {
	store, err := NewMemoryStore(StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	i, err := New(Options{Store: store, Redactor: redactTest, MaxStages: 2})
	if err != nil {
		t.Fatal(err)
	}
	ctx := event.StartActivity(t.Context())
	fields := map[string]string{"value": "secret"}
	for _, status := range []string{"started", "running", "completed"} {
		if !i.Record(ctx, Observation{ID: "one", Category: "custom", Title: "secret title", Status: status, Data: fields}) {
			t.Fatal("dropped")
		}
	}
	fields["value"] = "mutated"
	if err := i.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	e, err := store.Get(t.Context(), "one")
	if err != nil {
		t.Fatal(err)
	}
	if e.Title != "[redacted] title" || e.Data["value"] != "[redacted]" || e.ActivityID != event.ActivityFrom(ctx).ID || len(e.Stages) != 2 || !e.Truncated || e.Incomplete {
		t.Fatalf("bad entry: %+v", e)
	}
	e.Data["value"] = "mutation"
	e2, _ := store.Get(t.Context(), "one")
	if e2.Data["value"] != "[redacted]" {
		t.Fatal("mutable snapshot")
	}
	if i.Record(ctx, Observation{}) {
		t.Fatal("accepted after close")
	}
}

// TestRedactorFailureDiscards verifies error, panic, timeout and missing configuration fail closed.
func TestRedactorFailureDiscards(t *testing.T) {
	if _, err := New(Options{}); !errors.Is(err, ErrInvalidOptions) {
		t.Fatal(err)
	}
	for _, kind := range []string{"error", "panic", "timeout"} {
		t.Run(kind, func(t *testing.T) {
			store, _ := NewMemoryStore(StoreOptions{})
			i, err := New(Options{Store: store, Timeout: time.Millisecond, Redactor: func(ctx context.Context, _, v string) (string, error) {
				switch kind {
				case "error":
					return "", errors.New("secret")
				case "panic":
					panic("secret")
				default:
					<-ctx.Done()
					return v, nil
				}
			}})
			if err != nil {
				t.Fatal(err)
			}
			i.Record(t.Context(), Observation{ID: "one", Category: "custom", Title: "secret"})
			if err := i.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			page, _ := store.List(t.Context(), Query{})
			if len(page.Entries) != 0 || i.Diagnostics(t.Context()).RedactionFailures != 1 {
				t.Fatal("unsafe observation stored")
			}
		})
	}
}

// TestMemoryPaginationRetention verifies keyset ordering, expiration and count/byte eviction.
func TestMemoryPaginationRetention(t *testing.T) {
	s, _ := NewMemoryStore(StoreOptions{MaxEntries: 2, MaxBytes: 4096, Retention: time.Hour})
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	for _, id := range []string{"a", "b", "c"} {
		if err := s.Apply(t.Context(), Observation{ID: id, Time: now, Category: "custom", Status: "completed"}); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.List(t.Context(), Query{Limit: 1})
	if err != nil || len(p.Entries) != 1 || p.Entries[0].ID != "c" || p.Next == "" {
		t.Fatalf("%+v %v", p, err)
	}
	q, _ := s.List(t.Context(), Query{Limit: 1, Cursor: p.Next})
	if len(q.Entries) != 1 || q.Entries[0].ID != "b" {
		t.Fatalf("%+v", q)
	}
	if _, err := s.Get(t.Context(), "a"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	stats, _ := s.Stats(t.Context())
	if stats.Evicted != 1 {
		t.Fatal(stats)
	}
	now = now.Add(2 * time.Hour)
	p, _ = s.List(t.Context(), Query{})
	if len(p.Entries) != 0 {
		t.Fatal("expired entries visible")
	}
	if err := s.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	stats, _ = s.Stats(t.Context())
	if stats.Entries != 0 || stats.Bytes != 0 || stats.Evicted != 3 {
		t.Fatal(stats)
	}
}
