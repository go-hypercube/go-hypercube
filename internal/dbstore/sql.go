package dbstore

import (
	"context"
	"database/sql"
	"fmt"
)

// ExecuteSQLStatements executes SQL in order in the supplied transaction.
// The caller owns committing or rolling back the transaction.
func ExecuteSQLStatements(ctx context.Context, tx *sql.Tx, statements []string) error {
	for _, stmt := range statements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec statement %q: %w", stmt, err)
		}
	}
	return nil
}
