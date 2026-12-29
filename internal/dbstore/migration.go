package dbstore

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
)

const migrationsTable = "hypercube_migrations"

type MigrationEntry struct {
	Namespace string
	Name      string
	AppliedAt time.Time
}

func (s Store) ValidateMigrationKey(namespace, name string) error {
	return s.validateHistoryKey("migration", namespace, name)
}

func (s Store) EnsureMigrationsTable(ctx context.Context) error {
	keyType := s.historyKeyType()
	_, err := s.DB.ExecContext(ctx, fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %s (
 id %s,
			namespace %s NOT NULL,
			name      %s NOT NULL,
			applied_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE (namespace, name)
		)`, migrationsTable, generatedPrimaryKey(s.Dialect), keyType, keyType))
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
	if err := s.ValidateMigrationKey(namespace, name); err != nil {
		return err
	}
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

// AppliedMigrations lists history for one namespace, or every namespace if nil.
func (s Store) AppliedMigrations(ctx context.Context, namespace *string) ([]*MigrationEntry, error) {
	timestamp := "applied_at"
	if s.Dialect == database.MySQL {
		// TIMESTAMP has whole-second precision. Fetch the instant directly,
		// independent of the driver's parseTime and session time zone.
		timestamp = "UNIX_TIMESTAMP(applied_at)"
	}
	query := strings.Builder{}
	fmt.Fprintf(&query, "SELECT namespace, name, %s FROM %s", timestamp, migrationsTable)
	var args []any
	if namespace != nil {
		fmt.Fprintf(&query, " WHERE namespace = %s", s.Dialect.Placeholder(1))
		args = append(args, *namespace)
	}
	query.WriteString(" ORDER BY applied_at DESC, name DESC")

	rows, err := s.DB.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*MigrationEntry
	for rows.Next() {
		entry := new(MigrationEntry)
		var seconds int64
		var timestampDest any = &entry.AppliedAt
		if s.Dialect == database.MySQL {
			timestampDest = &seconds
		}
		if err := rows.Scan(&entry.Namespace, &entry.Name, timestampDest); err != nil {
			return nil, err
		}
		if s.Dialect == database.MySQL {
			entry.AppliedAt = time.Unix(seconds, 0).UTC()
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

// ListAppliedMigrations also works before the first migration, without requiring
// CREATE privileges. Rollback callers use AppliedMigrations after ensuring the
// table and propagate any history read failure.
func (s Store) ListAppliedMigrations(ctx context.Context, namespace *string) ([]*MigrationEntry, error) {
	entries, err := s.AppliedMigrations(ctx, namespace)
	if err == nil {
		return entries, nil
	}
	return nil, s.historyReadError(ctx, migrationsTable, err)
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
	if err := s.ValidateMigrationKey(namespace, name); err != nil {
		return err
	}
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
