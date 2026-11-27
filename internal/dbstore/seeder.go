package dbstore

import (
	"context"
	"fmt"
	"time"
)

const seedersTable = "hypercube_seeders"

// EnsureSeedersTable creates the seeder run tracking table if it does not exist,
// with a unique record per namespace and seeder name and a default completion
// timestamp. It is safe to call repeatedly and returns any database error.
func (s Store) EnsureSeedersTable(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %s (
			namespace VARCHAR(191) NOT NULL,
			name      VARCHAR(191) NOT NULL,
			run_at    TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (namespace, name)
		)`, seedersTable))
	return err
}

// HasSeederRunRecord reports whether the named seeder has a completed run record.
func (s Store) HasSeederRunRecord(ctx context.Context, namespace, name string) (bool, error) {
	query := fmt.Sprintf(
		`SELECT EXISTS(SELECT 1 FROM %s WHERE namespace = %s AND name = %s)`,
		seedersTable, s.Dialect.Placeholder(1), s.Dialect.Placeholder(2),
	)
	var exists bool
	if err := s.DB.QueryRowContext(ctx, query, namespace, name).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

// RecordSeederRun inserts a completed run record without executing the seeder.
func (s Store) RecordSeederRun(ctx context.Context, namespace, name string) error {
	query := fmt.Sprintf(
		`INSERT INTO %s (namespace, name) VALUES (%s, %s)`,
		seedersTable, s.Dialect.Placeholder(1), s.Dialect.Placeholder(2),
	)
	_, err := s.DB.ExecContext(ctx, query, namespace, name)
	return err
}

// DeleteSeederRunRecord removes a completed run record without changing seeded data.
func (s Store) DeleteSeederRunRecord(ctx context.Context, namespace, name string) error {
	query := fmt.Sprintf(
		`DELETE FROM %s WHERE namespace = %s AND name = %s`,
		seedersTable, s.Dialect.Placeholder(1), s.Dialect.Placeholder(2),
	)
	_, err := s.DB.ExecContext(ctx, query, namespace, name)
	return err
}

// SeederRunTimes returns recorded completion times keyed by seeder name within
// namespace. Seeders without a run record are omitted; no matching records yield
// an empty, non-nil map. Query, scan, and row iteration errors are returned.
func (s Store) SeederRunTimes(ctx context.Context, namespace string) (map[string]time.Time, error) {
	query := fmt.Sprintf(
		`SELECT name, run_at FROM %s WHERE namespace = %s`,
		seedersTable, s.Dialect.Placeholder(1),
	)
	rows, err := s.DB.QueryContext(ctx, query, namespace)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	result := make(map[string]time.Time)
	for rows.Next() {
		var name string
		var ranAt time.Time
		if err := rows.Scan(&name, &ranAt); err != nil {
			return nil, err
		}
		result[name] = ranAt
	}
	return result, rows.Err()
}

// ReplaceSeederRunRecord atomically replaces a prior completion record. A failed
// insert preserves the old success record, so retrying cannot erase history.
func (s Store) ReplaceSeederRunRecord(ctx context.Context, namespace, name string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin seeder record replacement: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	query := fmt.Sprintf("DELETE FROM %s WHERE namespace = %s AND name = %s", seedersTable, s.Dialect.Placeholder(1), s.Dialect.Placeholder(2))
	if _, err := tx.ExecContext(ctx, query, namespace, name); err != nil {
		return fmt.Errorf("delete old seeder record: %w", err)
	}
	query = fmt.Sprintf("INSERT INTO %s (namespace, name) VALUES (%s, %s)", seedersTable, s.Dialect.Placeholder(1), s.Dialect.Placeholder(2))
	if _, err := tx.ExecContext(ctx, query, namespace, name); err != nil {
		return fmt.Errorf("insert seeder record: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit seeder record: %w", err)
	}
	return nil
}
