package dbstore

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/go-hypercube/go-hypercube/database"
)

// Bound each component of the MySQL history tables' composite primary keys.
const mysqlHistoryKeyBytes = 764

func (s Store) validateHistoryKey(kind, namespace, name string) error {
	if s.Dialect == database.MySQL && (len(namespace) > mysqlHistoryKeyBytes || len(name) > mysqlHistoryKeyBytes) {
		return fmt.Errorf("MySQL %s namespace and name must each fit in %d bytes (got %d and %d)", kind, mysqlHistoryKeyBytes, len(namespace), len(name))
	}
	return nil
}

func (s Store) historyKeyType() string {
	if s.Dialect == database.MySQL {
		return fmt.Sprintf("VARBINARY(%d)", mysqlHistoryKeyBytes)
	}
	return "TEXT"
}

// historyReadError treats only an absent framework history table as empty.
func (s Store) historyReadError(ctx context.Context, table string, err error) error {
	var probe string
	switch s.Dialect {
	case database.Postgres:
		var state interface{ SQLState() string }
		if errors.As(err, &state) && state.SQLState() == "42P01" {
			probe = fmt.Sprintf("SELECT to_regclass('%s') IS NULL", table)
		}
	case database.MySQL:
		// go-sql-driver/mysql exposes the server error number in its message.
		if strings.HasPrefix(err.Error(), "Error 1146 (42S02):") || strings.HasPrefix(err.Error(), "Error 1146:") {
			probe = fmt.Sprintf(`SELECT NOT EXISTS (SELECT 1 FROM information_schema.tables
				WHERE table_schema = DATABASE() AND table_name = '%s')`, table)
		}
	case database.SQLite:
		// SQLite uses the same result code for missing tables and SQL syntax errors.
		missing := "no such table: " + table
		if err.Error() == missing || err.Error() == "SQL logic error: "+missing+" (1)" {
			return nil
		}
	}
	// A missing relation inside a view or a row-security policy is a real
	// read failure. Only treat an absent history table as empty.
	if probe != "" {
		var absent bool
		if probeErr := s.DB.QueryRowContext(ctx, probe).Scan(&absent); probeErr != nil {
			return errors.Join(err, fmt.Errorf("check for %s: %w", table, probeErr))
		}
		if absent {
			return nil
		}
	}
	return err
}
