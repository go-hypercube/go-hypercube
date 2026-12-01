package dbstore

import (
	"context"
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
)

const seedersTable = "hypercube_seeders"

func (s Store) ValidateSeederKey(namespace, name string) error {
	return s.validateHistoryKey("seeder", namespace, name)
}

func (s Store) EnsureSeedersTable(ctx context.Context) error {
	keyType := s.historyKeyType()
	runType := "TIMESTAMP"
	if s.Dialect == database.Postgres {
		runType = "TIMESTAMPTZ"
	}
	history := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS hypercube_seeders (
		namespace %s NOT NULL, name %s NOT NULL,
		run_at %s NOT NULL DEFAULT CURRENT_TIMESTAMP, PRIMARY KEY (namespace, name))`, keyType, keyType, runType)
	claims := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS hypercube_seeder_claims (
		namespace %s NOT NULL, name %s NOT NULL, token VARCHAR(36) NOT NULL, PRIMARY KEY (namespace, name))`, keyType, keyType)
	if s.Dialect == database.Postgres {
		// Serialize first-use catalog changes across connections. The advisory
		// lock ends with this statement, before any seeder callback.
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		_, err := s.DB.ExecContext(ctx, `DO $setup$ BEGIN
			PERFORM pg_advisory_xact_lock(hashtext('hypercube_seeders.schema'));
			`+history+`;
			`+claims+`;
		END $setup$`)
		return err
	}
	if _, err := s.DB.ExecContext(ctx, history); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, claims)
	return err
}

// ClaimSeeder admits one runner across all clients sharing the database.
// The callback can use the entire connection pool while the claim exists.
func (s Store) ClaimSeeder(ctx context.Context, namespace, name, token string) (bool, error) {
	if err := s.ValidateSeederKey(namespace, name); err != nil {
		return false, err
	}
	insert := "INSERT INTO"
	conflict := " ON CONFLICT (namespace, name) DO NOTHING"
	if s.Dialect == database.MySQL {
		insert, conflict = "INSERT IGNORE INTO", ""
	}
	query := fmt.Sprintf("%s hypercube_seeder_claims (namespace, name, token) VALUES (%s, %s, %s)%s",
		insert, s.Dialect.Placeholder(1), s.Dialect.Placeholder(2), s.Dialect.Placeholder(3), conflict)
	result, err := s.DB.ExecContext(ctx, query, namespace, name, token)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (s Store) ReleaseSeeder(ctx context.Context, namespace, name, token string) error {
	query := fmt.Sprintf("DELETE FROM hypercube_seeder_claims WHERE namespace = %s AND name = %s AND token = %s",
		s.Dialect.Placeholder(1), s.Dialect.Placeholder(2), s.Dialect.Placeholder(3))
	_, err := s.DB.ExecContext(ctx, query, namespace, name, token)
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
	if err := s.ValidateSeederKey(namespace, name); err != nil {
		return err
	}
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
	times, err := s.readSeederRunTimes(ctx, namespace)
	if err != nil {
		if err := s.historyReadError(ctx, seedersTable, err); err != nil {
			return nil, err
		}
		return map[string]time.Time{}, nil
	}
	return times, nil
}

func (s Store) readSeederRunTimes(ctx context.Context, namespace string) (map[string]time.Time, error) {
	columns := "name, run_at"
	if s.Dialect == database.MySQL {
		columns = "name, UNIX_TIMESTAMP(run_at)"
	}
	query := fmt.Sprintf("SELECT %s FROM %s WHERE namespace = %s", columns, seedersTable, s.Dialect.Placeholder(1))
	rows, err := s.DB.QueryContext(ctx, query, namespace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	times := make(map[string]time.Time)
	for rows.Next() {
		var name string
		var ranAt time.Time
		if s.Dialect == database.MySQL {
			var seconds int64
			if err := rows.Scan(&name, &seconds); err != nil {
				return nil, err
			}
			ranAt = time.Unix(seconds, 0).UTC()
		} else if err := rows.Scan(&name, &ranAt); err != nil {
			return nil, err
		}
		times[name] = ranAt
	}
	return times, rows.Err()
}

// ReplaceSeederRunRecord atomically replaces a prior completion record. A failed
// insert preserves the old success record, so retrying cannot erase history.
func (s Store) ReplaceSeederRunRecord(ctx context.Context, namespace, name string) error {
	if err := s.ValidateSeederKey(namespace, name); err != nil {
		return err
	}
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
