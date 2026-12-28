// Package database defines database settings shared by the framework and its stores.
package database

import (
	"errors"
	"fmt"
	"strings"
)

// Dialect identifies a supported SQL backend.
type Dialect string

const (
	// Postgres selects PostgreSQL syntax.
	Postgres Dialect = "postgres"
	// MySQL selects MySQL syntax.
	MySQL Dialect = "mysql"
	// SQLite selects SQLite syntax.
	SQLite Dialect = "sqlite"
)

// ErrUnsupportedDialect identifies an unknown SQL dialect.
var ErrUnsupportedDialect = errors.New("unsupported database dialect")

// Validate rejects empty and unsupported dialects.
func (d Dialect) Validate() error {
	switch d {
	case Postgres, MySQL, SQLite:
		return nil
	default:
		return fmt.Errorf("%q: %w", d, ErrUnsupportedDialect)
	}
}

// Placeholder returns the parameter marker for the one-based index n.
// The dialect must have passed Validate.
func (d Dialect) Placeholder(n int) string {
	if d == Postgres {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}

// Bind translates question-mark parameters in a private SQL template.
// Every question mark is a parameter, including those in quoted text or comments;
// this helper does not parse arbitrary SQL or PostgreSQL question-mark operators.
// Numbering starts at one for each call. The dialect must have passed Validate.
func (d Dialect) Bind(query string) string {
	if d != Postgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	parameter := 1
	for _, char := range query {
		if char == '?' {
			b.WriteString(d.Placeholder(parameter))
			parameter++
		} else {
			b.WriteRune(char)
		}
	}
	return b.String()
}

// NowMicros returns a SQL expression for database server Unix epoch microseconds.
// SQLite's effective clock resolution may be milliseconds. It panics if the
// dialect has not passed Validate.
func (d Dialect) NowMicros() string {
	switch d {
	case Postgres:
		return "CAST(EXTRACT(EPOCH FROM clock_timestamp()) * 1000000 AS BIGINT)"
	case MySQL:
		// Both functions use the session time zone. UTC_TIMESTAMP would apply a
		// non-UTC session offset twice when interpreted by UNIX_TIMESTAMP.
		return "CAST(UNIX_TIMESTAMP(CURRENT_TIMESTAMP(6)) * 1000000 AS SIGNED)"
	case SQLite:
		return "CAST((julianday('now') - 2440587.5) * 86400000000 AS INTEGER)"
	default:
		panic("unsupported database dialect")
	}
}
