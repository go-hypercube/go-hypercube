package inspect

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestQueueAdmissionIsNonblockingAndCloseCancels verifies bounded overload without sleeps.
func TestQueueAdmissionIsNonblockingAndCloseCancels(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	i, err := New(Options{QueueSize: 1, Redactor: func(ctx context.Context, _, v string) (string, error) {
		once.Do(func() { close(entered); <-release })
		return v, ctx.Err()
	}})
	if err != nil {
		t.Fatal(err)
	}
	i.Record(t.Context(), Observation{ID: "first"})
	<-entered
	if !i.Record(t.Context(), Observation{ID: "queued"}) {
		t.Fatal("queue rejected capacity")
	}
	if i.Record(t.Context(), Observation{ID: "dropped"}) {
		t.Fatal("queue blocked or exceeded capacity")
	}
	close(release)
	if err := i.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if i.Diagnostics(t.Context()).QueueDrops != 1 {
		t.Fatal("unaccounted loss")
	}
}

// TestOutOfOrderAndAtomicEntries verifies missing observations are distinguished from single events.
func TestOutOfOrderAndAtomicEntries(t *testing.T) {
	s, _ := NewMemoryStore(StoreOptions{})
	now := time.Now().UTC()
	if err := s.Apply(t.Context(), Observation{ID: "one", Category: "requests", Status: "failed", Time: now, Error: "failure"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(t.Context(), Observation{ID: "one", Category: "requests", Status: "started", Time: now.Add(-time.Second)}); err != nil {
		t.Fatal(err)
	}
	e, _ := s.Get(t.Context(), "one")
	if e.Status != "failed" || e.Incomplete || !e.Failed || e.Error != "failure" {
		t.Fatalf("regressed terminal state %+v", e)
	}
	if err := s.Apply(t.Context(), Observation{ID: "atomic", Category: "logs", Status: "completed", Instant: true}); err != nil {
		t.Fatal(err)
	}
	e, _ = s.Get(t.Context(), "atomic")
	if e.Incomplete {
		t.Fatal("atomic event incomplete")
	}
}

// failingStore simulates unavailable history without affecting business work.
type failingStore struct{ Store }

// Apply returns a sensitive storage error which diagnostics must never expose.
func (failingStore) Apply(context.Context, Observation) error { return errors.New("storage-secret") }

// TestStorageFailuresRemainSafeAndErrorsAreNavigable verifies storage isolation and exception entries.
func TestStorageFailuresRemainSafeAndErrorsAreNavigable(t *testing.T) {
	base, _ := NewMemoryStore(StoreOptions{})
	i, _ := New(Options{Redactor: redactTest, Store: failingStore{base}})
	if !i.Record(t.Context(), Observation{ID: "failed", Error: "secret"}) {
		t.Fatal("failed admission")
	}
	if err := i.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if i.Diagnostics(t.Context()).StorageFailures == 0 {
		t.Fatal("missing storage failure")
	}
	j, _ := New(Options{Redactor: redactTest})
	j.Record(t.Context(), Observation{ID: "req", Category: "requests", Status: "failed", Error: "secret", RootID: "root"})
	if err := j.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	p, err := j.Store().List(t.Context(), Query{Category: "errors", Related: "root"})
	if err != nil || len(p.Entries) != 1 || strings.Contains(p.Entries[0].Error, "secret") {
		t.Fatalf("missing exception %+v %v", p, err)
	}
}

// TestLargeStageHistoryFitsEntryBudget verifies histories shrink before losing an outcome.
func TestLargeStageHistoryFitsEntryBudget(t *testing.T) {
	s, _ := NewMemoryStore(StoreOptions{})
	now := time.Now().UTC()
	for n := range 20 {
		status := "running"
		if n == 0 {
			status = "started"
		}
		if n == 19 {
			status = "failed"
		}
		err := s.Apply(t.Context(), Observation{ID: "large", Category: "custom", Status: status, Time: now.Add(time.Duration(n) * time.Millisecond), Error: strings.Repeat("redacted", 1000)})
		if err != nil {
			t.Fatalf("lost outcome at stage %d: %v", n, err)
		}
	}
	e, err := s.Get(t.Context(), "large")
	if err != nil || e.Status != "failed" || !e.Truncated || entryBytes(e) > 64<<10 {
		t.Fatalf("invalid bounded history %+v %v", e, err)
	}
}

// panicError proves an observer cannot trust application error formatting.
type panicError struct{}

// Error panics to simulate a broken application error implementation.
func (panicError) Error() string { panic("private error object") }

// TestWatcherErrorFormattingCannotPanicBusinessWork verifies formatting isolation.
func TestWatcherErrorFormattingCannotPanicBusinessWork(t *testing.T) {
	i, _ := New(Options{Redactor: redactTest})
	finish := i.start(t.Context(), "custom", "failure", nil)
	finish(panicError{})
	if err := i.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	p, _ := i.Store().List(t.Context(), Query{Category: "custom"})
	if len(p.Entries) != 1 || p.Entries[0].Error != "error description unavailable" {
		t.Fatal(p)
	}
}

// TestPhaseHistoryAndTruncationDiagnostics verifies phases survive merging and clipping is visible.
func TestPhaseHistoryAndTruncationDiagnostics(t *testing.T) {
	i, _ := New(Options{Redactor: redactTest, MaxStages: 2})
	for _, phase := range []string{"prepare", "enqueue", "deliver"} {
		i.Record(t.Context(), Observation{ID: "phases", Category: "notifications", Status: "completed", Phase: phase})
	}
	if err := i.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	e, err := i.Store().Get(t.Context(), "phases")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Stages) != 2 || e.Stages[0].Phase != "enqueue" || e.Stages[1].Phase != "deliver" {
		t.Fatalf("lost phases %+v", e.Stages)
	}
	if i.Diagnostics(t.Context()).Retention.HistoryTruncated != 1 {
		t.Fatal("history clipping is invisible in diagnostics")
	}
}
