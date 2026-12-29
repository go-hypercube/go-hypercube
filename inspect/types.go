// Package inspect provides an opt-in, best-effort developer activity workbench.
// Histories are redacted diagnostics, not an audit log or telemetry exporter.
package inspect

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrInvalidOptions identifies incomplete or invalid inspection configuration.
	ErrInvalidOptions = errors.New("invalid inspection options")
	// ErrNotFound means an entry expired, was pruned, or never existed.
	ErrNotFound = errors.New("inspection entry not found")
	// ErrInvalidQuery identifies malformed pagination or filter input.
	ErrInvalidQuery = errors.New("invalid inspection query")
	// ErrTooLarge identifies observations that cannot fit the configured entry budget.
	ErrTooLarge = errors.New("inspection entry too large")
	// ErrAttached means the inspector already has a host subscription.
	ErrAttached = errors.New("inspector already attached or closed")
)

// Observation is a detached, explicit snapshot. Data accepts strings only;
// arbitrary application objects are never serialized by the inspector.
type Observation struct {
	// ID joins stages of one logical invocation; empty generates a new public ID.
	ID string
	// Category selects the watcher, for example requests, jobs, queries or logs.
	Category string
	// Source identifies the publishing application or plugin namespace.
	Source string
	// Title is a short, redacted human-readable description.
	Title string
	// Status is started, running, completed, failed, skipped, or a watcher stage.
	Status string
	// Phase identifies a watcher-specific preparation, delivery or transaction phase.
	Phase string
	// Time records when the stage occurred; zero selects admission time.
	Time time.Time
	// Duration measures elapsed invocation time.
	Duration time.Duration
	// ActivityID identifies this execution scope.
	ActivityID string
	// ParentID identifies the enclosing execution scope.
	ParentID string
	// RootID identifies the outermost execution scope.
	RootID string
	// MessageID joins a dispatch and deliveries, including across processes.
	MessageID string
	// Error is free-form failure text, always passed through the redactor.
	Error string
	// Data contains explicitly captured metadata and enabled previews.
	Data map[string]string
	// Truncated signals an omitted preview or bounded history.
	Truncated bool
	// Instant identifies an atomic event that has no separate start/outcome pair.
	Instant bool
	// MaxStages caps retained stages; zero selects 32, at most 128.
	MaxStages int `json:"-"`
}

// Stage captures one bounded lifecycle observation after redaction.
type Stage struct {
	// Phase retains the watcher-specific phase alongside its outcome.
	Phase string
	// Time orders the observation within its invocation.
	Time time.Time
	// Status identifies the execution or settlement phase.
	Status string
	// Duration measures elapsed invocation time at this stage.
	Duration time.Duration
	// Error describes this stage's failure after redaction.
	Error string
}

// Entry is the current, merged view of one invocation.
type Entry struct {
	// Observation holds the latest merged metadata.
	Observation
	// Stages is a bounded chronological history.
	Stages []Stage
	// Started indicates whether a start observation was captured.
	Started bool
	// Finished indicates whether a terminal outcome was captured.
	Finished bool
	// Incomplete indicates a missing start or terminal observation.
	Incomplete bool
	// Failed remains true after any failed stage, including a later successful settlement.
	Failed bool
}

// Query selects a newest-first keyset page. Zero values select all entries.
type Query struct {
	// Category restricts results to one watcher.
	Category string
	// Source restricts results to one publishing scope.
	Source string
	// Status restricts results to the latest status.
	Status string
	// Search matches title, error and captured data without interpreting syntax.
	Search string
	// Failures selects entries with any failed stage.
	Failures bool
	// Related selects matching root, activity, parent, or message identity.
	Related string
	// Before excludes entries at or after this time.
	Before time.Time
	// Cursor resumes the next page; use only cursors returned by List.
	Cursor string
	// Limit defaults to 50 and is capped at 200.
	Limit int
}

// Page contains detached entries and a continuation cursor.
type Page struct {
	// Entries is ordered newest first by creation time and public ID.
	Entries []Entry
	// Next is empty when no further entries match.
	Next string
}

// Retention reports currently retained data and lifetime evictions.
type Retention struct {
	// Entries counts physically retained records, including expired records awaiting cleanup.
	Entries int64
	// Bytes counts encoded retained payload bytes.
	Bytes int64
	// HistoryTruncated counts retained entries whose stage history or payload was clipped.
	HistoryTruncated int64
	// Evicted counts expiration and capacity removals.
	Evicted uint64
}

// Store merges redacted observations. Implementations must be concurrency-safe,
// honor cancellation, and leave ownership of supplied connections with callers.
type Store interface {
	// Apply merges one stage and enforces count and payload limits.
	Apply(context.Context, Observation) error
	// List returns a detached newest-first page, excluding expired entries.
	List(context.Context, Query) (Page, error)
	// Get returns detached detail or ErrNotFound, excluding expired entries.
	Get(context.Context, string) (Entry, error)
	// Prune removes expired entries and enforces configured capacity.
	Prune(context.Context) error
	// Stats reports retention accounting without exposing captured data.
	Stats(context.Context) (Retention, error)
}

// StoreOptions bounds history; zero values select the store's documented defaults.
type StoreOptions struct {
	// MaxEntries caps physically retained invocations.
	MaxEntries int
	// MaxBytes caps encoded retained entry bytes.
	MaxBytes int64
	// Retention bounds entry age from its first captured observation.
	Retention time.Duration
}

// Redactor removes application secrets from each captured string, including errors.
// It must be concurrency-safe and honor cancellation. Returning an error discards
// the whole observation. Credential and known secret preview fields are removed first.
type Redactor func(ctx context.Context, field, value string) (string, error)

// Previews enables otherwise disabled content capture. Each preview is at most 8 KiB.
type Previews struct {
	// Headers enables noncredential HTTP headers.
	Headers bool
	// Bodies enables consumed HTTP bodies with a supported structured content type.
	Bodies bool
	// Bindings enables explicitly supplied SQL argument previews.
	Bindings bool
	// CacheValues enables cache values.
	CacheValues bool
	// Content enables mail and SMS content.
	Content bool
}
