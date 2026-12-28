//go:build cgo

package main

import (
	"testing"

	"github.com/go-hypercube/go-hypercube/database"
)

// TestSQLite exercises the same scenario against a private in-memory database.
func TestSQLite(t *testing.T) { testDataHelpers(t, "sqlite3", ":memory:", database.SQLite) }
