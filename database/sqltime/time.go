// Package sqltime shares UTC timestamp storage conventions between SQL stores.
package sqltime

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
)

// Layout is SQLite's fixed-width UTC representation, ordered chronologically as text.
const Layout = "2006-01-02T15:04:05.000000Z"

// Type returns the timestamp column type for an already validated dialect.
func Type(d database.Dialect) string {
	switch d {
	case database.Postgres:
		return "TIMESTAMPTZ(6)"
	case database.MySQL:
		return "DATETIME(6)"
	default:
		return "TEXT"
	}
}

// Normalize removes monotonic clock data and converts an instant to UTC microseconds.
func Normalize(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// Pointer returns a detached, normalized optional instant.
func Pointer(t time.Time) *time.Time {
	t = Normalize(t)
	return &t
}

// Value binds a native datetime or SQLite's canonical text representation.
func Value(d database.Dialect, t time.Time) any {
	t = Normalize(t)
	if d == database.SQLite {
		return t.Format(Layout)
	}
	return t
}

// OptionalValue binds nil as SQL NULL and populated values as normalized instants.
func OptionalValue(d database.Dialect, t *time.Time) any {
	if t == nil {
		return nil
	}
	return Value(d, *t)
}

// Scan returns a scanner that requires a non-null, valid timestamp.
func Scan(dst *time.Time) sql.Scanner { return scanner{required: dst} }

// ScanOptional returns a scanner that represents SQL NULL as a nil pointer.
func ScanOptional(dst **time.Time) sql.Scanner { return scanner{optional: dst} }

// scanner decodes native driver timestamps and canonical SQLite text.
type scanner struct {
	// required receives a non-null timestamp when scanning a required column.
	required *time.Time
	// optional receives a detached timestamp or nil when scanning a nullable column.
	optional **time.Time
}

// Scan implements sql.Scanner without accepting invalid timestamps as zero times.
func (s scanner) Scan(src any) error {
	if src == nil {
		if s.optional == nil {
			return fmt.Errorf("sqltime: unexpected NULL timestamp")
		}
		*s.optional = nil
		return nil
	}
	var t time.Time
	var err error
	switch v := src.(type) {
	case time.Time:
		t = v
	case string:
		t, err = time.Parse(Layout, v)
	case []byte:
		t, err = time.Parse(Layout, string(v))
	default:
		return fmt.Errorf("sqltime: unsupported timestamp type %T", src)
	}
	if err != nil {
		return fmt.Errorf("sqltime: parse timestamp: %w", err)
	}
	if s.required != nil {
		*s.required = Normalize(t)
	} else {
		*s.optional = Pointer(t)
	}
	return nil
}
