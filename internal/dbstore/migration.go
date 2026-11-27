package dbstore

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const migrationsTable = "hypercube_migrations"

type MigrationEntry struct {
	Namespace string
	Name      string
	AppliedAt time.Time
}

func (s Store) EnsureMigrationsTable(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %s (
			namespace VARCHAR(191) NOT NULL,
			name      VARCHAR(191) NOT NULL,
			applied_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (namespace, name)
		)`, migrationsTable))
	return err
}

// IsMigrationApplied reports whether the named migration has an applied history record.
func (s Store) IsMigrationApplied(ctx context.Context, namespace, name string) (bool, error) {
	query := fmt.Sprintf(
		`SELECT EXISTS(SELECT 1 FROM %s WHERE namespace = %s AND name = %s)`,
		migrationsTable, s.Dialect.Placeholder(1), s.Dialect.Placeholder(2),
	)
	var exists bool
	if err := s.DB.QueryRowContext(ctx, query, namespace, name).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

// RecordAppliedMigration inserts an applied history record without executing migration SQL.
func (s Store) RecordAppliedMigration(ctx context.Context, namespace, name string) error {
	query := fmt.Sprintf(
		`INSERT INTO %s (namespace, name) VALUES (%s, %s)`,
		migrationsTable, s.Dialect.Placeholder(1), s.Dialect.Placeholder(2),
	)
	_, err := s.DB.ExecContext(ctx, query, namespace, name)
	return err
}

// DeleteAppliedMigrationRecord removes an applied history record without running rollback SQL.
func (s Store) DeleteAppliedMigrationRecord(ctx context.Context, namespace, name string) error {
	query := fmt.Sprintf(
		`DELETE FROM %s WHERE namespace = %s AND name = %s`,
		migrationsTable, s.Dialect.Placeholder(1), s.Dialect.Placeholder(2),
	)
	_, err := s.DB.ExecContext(ctx, query, namespace, name)
	return err
}

func (s Store) AppliedMigrations(ctx context.Context, namespace string) ([]*MigrationEntry, error) {
	query := strings.Builder{}
	fmt.Fprintf(&query, "SELECT namespace, name, applied_at FROM %s", migrationsTable)
	if namespace != "" {
		fmt.Fprintf(&query, " WHERE namespace = %s", s.Dialect.Placeholder(1))
	}
	query.WriteString(" ORDER BY applied_at DESC, name DESC")

	var args []any
	if namespace != "" {
		args = append(args, namespace)
	}
	rows, err := s.DB.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*MigrationEntry
	for rows.Next() {
		var namespace string
		var name string
		var appliedAt time.Time
		if err := rows.Scan(&namespace, &name, &appliedAt); err != nil {
			return nil, err
		}
		result = append(result, &MigrationEntry{
			Namespace: namespace,
			Name:      name,
			AppliedAt: appliedAt,
		})
	}
	return result, rows.Err()
}

// ApplyMigration executes up SQL and inserts its history record in one transaction.
func (s Store) ApplyMigration(ctx context.Context, namespace, name string, statements []string) error {
	return s.runMigration(ctx, namespace, name, statements, true)
}

// RevertMigration executes down SQL and deletes its history record in one transaction.
func (s Store) RevertMigration(ctx context.Context, namespace, name string, statements []string) error {
	return s.runMigration(ctx, namespace, name, statements, false)
}

// runMigration commits SQL and its history update together. Atomic DDL requires
// a database with transactional DDL; MySQL DDL may implicitly commit.
func (s Store) runMigration(ctx context.Context, namespace, name string, statements []string, up bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := ExecuteSQLStatements(ctx, tx, statements); err != nil {
		return err
	}
	var query string
	if up {
		query = fmt.Sprintf("INSERT INTO %s (namespace, name) VALUES (%s, %s)", migrationsTable, s.Dialect.Placeholder(1), s.Dialect.Placeholder(2))
	} else {
		query = fmt.Sprintf("DELETE FROM %s WHERE namespace = %s AND name = %s", migrationsTable, s.Dialect.Placeholder(1), s.Dialect.Placeholder(2))
	}
	if _, err := tx.ExecContext(ctx, query, namespace, name); err != nil {
		return fmt.Errorf("record migration: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration: %w", err)
	}
	return nil
}
