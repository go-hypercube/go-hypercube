// Package database defines database settings shared by the framework and its stores.
package database

import (
	"errors"
	"fmt"
)

type Dialect string

const (
	Postgres Dialect = "postgres"
	MySQL    Dialect = "mysql"
	SQLite   Dialect = "sqlite"
)

var ErrUnsupportedDialect = errors.New("unsupported database dialect")

func (d Dialect) Validate() error {
	switch d {
	case Postgres, MySQL, SQLite:
		return nil
	default:
		return fmt.Errorf("%q: %w", d, ErrUnsupportedDialect)
	}
}

func (d Dialect) Placeholder(n int) string {
	if d == Postgres {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}
