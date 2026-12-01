// Package dbstore owns SQL execution and bookkeeping for migrations and seeders.
package dbstore

import (
	"database/sql"

	"github.com/go-hypercube/go-hypercube/database"
)

type Store struct {
	DB      *sql.DB
	Dialect database.Dialect
}
