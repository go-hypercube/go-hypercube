package inspect

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// MemoryStore owns a bounded, process-local history.
type MemoryStore struct {
	// mu protects history and retention accounting.
	mu sync.Mutex
	// options defines retention bounds.
	options StoreOptions
	// entries owns all retained snapshots.
	entries map[string]Entry
	// stats tracks payload bytes and evictions.
	stats Retention
	// now supplies wall time independently of event timestamps.
	now func() time.Time
}

// storeOptions validates and normalizes retention limits.
func storeOptions(o StoreOptions, sql bool) (StoreOptions, error) {
	if o.MaxEntries < 0 || o.MaxBytes < 0 || o.Retention < 0 {
		return o, ErrInvalidOptions
	}
	if o.MaxEntries == 0 {
		if sql {
			o.MaxEntries = 100000
		} else {
			o.MaxEntries = 10000
		}
	}
	if o.MaxBytes == 0 {
		if sql {
			o.MaxBytes = 256 << 20
		} else {
			o.MaxBytes = 32 << 20
		}
	}
	if o.Retention == 0 {
		if sql {
			o.Retention = 24 * time.Hour
		} else {
			o.Retention = time.Hour
		}
	}
	return o, nil
}

// NewMemoryStore creates an empty history with 10,000 entries, 32 MiB, and one-hour defaults.
func NewMemoryStore(options StoreOptions) (*MemoryStore, error) {
	o, err := storeOptions(options, false)
	if err != nil {
		return nil, err
	}
	return &MemoryStore{options: o, entries: make(map[string]Entry), now: time.Now}, nil
}

// merge combines detached scalar metadata and bounds the chronological stage history.
func merge(previous Entry, o Observation) (Entry, error) {
	size := metadataSize(o)
	if size > 64<<10 || len(o.Data) > 128 {
		return Entry{}, ErrTooLarge
	}
	for key, value := range o.Data {
		size += len(key) + len(value)
		if size > 64<<10 {
			return Entry{}, ErrTooLarge
		}
	}
	o = detachObservation(o)
	e := previous
	if e.ID == "" {
		e = Entry{Observation: o}
		e.Data = make(map[string]string)
	}
	if e.Category != o.Category {
		return Entry{}, ErrInvalidOptions
	}
	// Creation time is stable so an evolving entry never moves across a pagination cursor.
	at := e.Time
	if len(previous.Stages) == 0 || !o.Time.Before(previous.Stages[len(previous.Stages)-1].Time) {
		e.Observation = o
	}
	e.Time = at
	e.Data = make(map[string]string, len(previous.Data)+len(o.Data))
	for k, v := range previous.Data {
		e.Data[k] = v
	}
	for k, v := range o.Data {
		e.Data[k] = v
	}
	e.Truncated = previous.Truncated || o.Truncated
	e.Started = previous.Started || o.Instant || o.Status == "started" || o.Status == "popped"
	e.Finished = previous.Finished || o.Instant || terminal(o.Status)
	e.Failed = previous.Failed || o.Error != "" || o.Status == "failed" || o.Status == "dead_lettered" || o.Status == "settlement_failed"
	e.Incomplete = !e.Started || !e.Finished
	e.Stages = append(append([]Stage(nil), previous.Stages...), Stage{Phase: o.Phase, Time: o.Time, Status: o.Status, Duration: o.Duration, Error: o.Error})
	sort.SliceStable(e.Stages, func(i, j int) bool { return e.Stages[i].Time.Before(e.Stages[j].Time) })
	limit := o.MaxStages
	if limit <= 0 {
		limit = 32
	}
	limit = min(limit, 128)
	if len(e.Stages) > limit {
		e.Stages = e.Stages[len(e.Stages)-limit:]
		e.Truncated = true
	}
	b, _ := json.Marshal(e)
	if len(b) > 64<<10 {
		e.Data = nil
		e.Truncated = true
		b, _ = json.Marshal(e)
		for len(b) > 64<<10 && len(e.Stages) > 1 {
			e.Stages = e.Stages[1:]
			b, _ = json.Marshal(e)
		}
		if len(b) > 64<<10 {
			return Entry{}, ErrTooLarge
		}
	}
	return e, nil
}

// terminal recognizes completed operations and confirmed job settlement only.
func terminal(status string) bool {
	switch status {
	case "completed", "failed", "skipped", "acked", "retried", "dead_lettered", "settlement_failed":
		return true
	}
	return false
}

// entryBytes measures the retained JSON representation.
func entryBytes(e Entry) int64 { b, _ := json.Marshal(e); return int64(len(b)) }

// cloneEntry detaches all mutable containers at store boundaries.
func cloneEntry(e Entry) Entry {
	out := e
	out.Data = make(map[string]string, len(e.Data))
	for k, v := range e.Data {
		out.Data[k] = v
	}
	out.Stages = append([]Stage(nil), e.Stages...)
	return out
}

// Apply merges a stage and prunes within one lock.
func (s *MemoryStore) Apply(ctx context.Context, o Observation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if o.ID == "" || o.Category == "" {
		return ErrInvalidOptions
	}
	if o.Time.IsZero() {
		o.Time = s.now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	previous := s.entries[o.ID]
	e, err := merge(previous, o)
	if err != nil {
		return err
	}
	if previous.ID != "" {
		s.stats.Bytes -= entryBytes(previous)
	}
	s.entries[o.ID] = e
	s.stats.Bytes += entryBytes(e)
	s.prune()
	return nil
}

// prune enforces expiry and capacity; callers hold mu.
func (s *MemoryStore) prune() {
	cutoff := s.now().Add(-s.options.Retention)
	for id, e := range s.entries {
		if !e.Time.After(cutoff) {
			s.remove(id)
		}
	}
	for len(s.entries) > s.options.MaxEntries || s.stats.Bytes > s.options.MaxBytes {
		var oldest Entry
		for _, e := range s.entries {
			if oldest.ID == "" || newer(oldest, e) {
				oldest = e
			}
		}
		if oldest.ID == "" {
			break
		}
		s.remove(oldest.ID)
	}
	s.stats.Entries = int64(len(s.entries))
}

// remove accounts for one retained record eviction; callers hold mu.
func (s *MemoryStore) remove(id string) {
	s.stats.Bytes -= entryBytes(s.entries[id])
	delete(s.entries, id)
	s.stats.Evicted++
}

// Prune removes expired records and enforces capacity explicitly.
func (s *MemoryStore) Prune(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	return nil
}

// Get returns an independent, nonexpired entry snapshot.
func (s *MemoryStore) Get(ctx context.Context, id string) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[id]
	if !ok || !e.Time.After(s.now().Add(-s.options.Retention)) {
		return Entry{}, ErrNotFound
	}
	return cloneEntry(e), nil
}

// Stats reports retained physical storage and cumulative evictions.
func (s *MemoryStore) Stats(ctx context.Context) (Retention, error) {
	if err := ctx.Err(); err != nil {
		return Retention{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	stats := s.stats
	for _, entry := range s.entries {
		if entry.Truncated {
			stats.HistoryTruncated++
		}
	}
	return stats, nil
}

// newer defines a stable total order for equal timestamp entries.
func newer(a, b Entry) bool {
	if a.Time.Equal(b.Time) {
		return a.ID > b.ID
	}
	return a.Time.After(b.Time)
}

// cursor encodes the last entry's immutable creation time and ID.
func cursor(e Entry) string {
	b, _ := json.Marshal([]string{e.Time.UTC().Format(time.RFC3339Nano), e.ID})
	return base64.RawURLEncoding.EncodeToString(b)
}

// queryCursor validates pagination before any storage query.
func queryCursor(q Query) (Entry, int, error) {
	limit := q.Limit
	if limit < 0 || len(q.Cursor) > 4096 || len(q.Search) > 4096 {
		return Entry{}, 0, ErrInvalidQuery
	}
	if limit == 0 {
		limit = 50
	}
	limit = min(limit, 200)
	if q.Cursor == "" {
		return Entry{}, limit, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(q.Cursor)
	if err != nil {
		return Entry{}, 0, ErrInvalidQuery
	}
	var values []string
	if json.Unmarshal(b, &values) != nil || len(values) != 2 || values[1] == "" {
		return Entry{}, 0, ErrInvalidQuery
	}
	at, err := time.Parse(time.RFC3339Nano, values[0])
	if err != nil {
		return Entry{}, 0, ErrInvalidQuery
	}
	return Entry{Observation: Observation{ID: values[1], Time: at}}, limit, nil
}

// matches implements identical portable filtering for each history backend.
func matches(e Entry, q Query, after Entry) bool {
	if q.Category != "" && q.Category != e.Category || q.Source != "" && q.Source != e.Source || q.Status != "" && q.Status != e.Status || q.Failures && !e.Failed {
		return false
	}
	if !q.Before.IsZero() && !e.Time.Before(q.Before) {
		return false
	}
	if after.ID != "" && !newer(after, e) {
		return false
	}
	if q.Related != "" && e.RootID != q.Related && e.ActivityID != q.Related && e.ParentID != q.Related && e.MessageID != q.Related {
		return false
	}
	if q.Search != "" {
		b, _ := json.Marshal(e.Data)
		if !strings.Contains(strings.ToLower(e.Title+" "+e.Error+" "+string(b)), strings.ToLower(q.Search)) {
			return false
		}
	}
	return true
}

// pageEntries sorts and bounds an already filtered result set.
func pageEntries(entries []Entry, limit int) Page {
	sort.Slice(entries, func(i, j int) bool { return newer(entries[i], entries[j]) })
	p := Page{Entries: entries}
	if len(entries) > limit {
		p.Entries = entries[:limit]
		p.Next = cursor(entries[limit-1])
	}
	return p
}

// List returns nonexpired entries with stable newest-first keyset pagination.
func (s *MemoryStore) List(ctx context.Context, q Query) (Page, error) {
	after, limit, err := queryCursor(q)
	if err != nil {
		return Page{}, err
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := make([]Entry, 0)
	for _, e := range s.entries {
		if e.Time.After(s.now().Add(-s.options.Retention)) && matches(e, q, after) {
			entries = append(entries, cloneEntry(e))
		}
	}
	return pageEntries(entries, limit), nil
}

// storageError wraps external failures without losing errors.Is semantics.
func storageError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("inspection storage: %w", err)
}
