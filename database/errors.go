package database

import "errors"

// ErrDatabaseRequired indicates that a SQL-backed feature has no database connection.
var ErrDatabaseRequired = errors.New("SQL database is required")
