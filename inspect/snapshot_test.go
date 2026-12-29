package inspect

import (
	"context"
	"strings"
	"testing"
	"unsafe"
)

// TestSnapshotsDoNotRetainLargeStringBackings verifies the byte budgets also detach substrings.
func TestSnapshotsDoNotRetainLargeStringBackings(t *testing.T) {
	input := strings.Repeat("input", 1<<18)
	policy := strings.Repeat("policy", 1<<18)
	i, err := New(Options{Redactor: func(_ context.Context, field, value string) (string, error) {
		if value != "" && unsafe.StringData(value) == unsafe.StringData(input) {
			t.Error("queue retained the original large string backing")
		}
		if field == "title" {
			return policy[:8], nil
		}
		return value, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !i.Record(t.Context(), Observation{ID: "one", Category: "custom", Title: input[:8], Data: map[string]string{"value": input[:8]}}) {
		t.Fatal("admission")
	}
	if err := i.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	entry, err := i.Store().Get(t.Context(), "one")
	if err != nil {
		t.Fatal(err)
	}
	if unsafe.StringData(entry.Title) == unsafe.StringData(policy) || unsafe.StringData(entry.Data["value"]) == unsafe.StringData(input) {
		t.Fatal("stored small fields retain large backing allocations")
	}
	store, _ := NewMemoryStore(StoreOptions{})
	if err := store.Apply(t.Context(), Observation{ID: "direct", Category: "custom", Title: input[:8]}); err != nil {
		t.Fatal(err)
	}
	direct, _ := store.Get(t.Context(), "direct")
	if unsafe.StringData(direct.Title) == unsafe.StringData(input) {
		t.Fatal("direct store writes retain large backing allocations")
	}
}
