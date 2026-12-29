package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/database/sqltime"
)

// SQLStore stores JSON records in hypercube_sessions with an indexed expiry.
type SQLStore struct {
	// DB is caller-owned.
	DB *sql.DB
	// Dialect selects SQL placeholders and upsert syntax.
	Dialect database.Dialect
	// clock supplies the current instant; nil uses time.Now.
	clock func() time.Time
}

// NewSQLStore validates dependencies without changing the database schema.
// Missing SQL returns an error matching database.ErrDatabaseRequired.
func NewSQLStore(db *sql.DB, d database.Dialect) (*SQLStore, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidOptions, database.ErrDatabaseRequired)
	}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return &SQLStore{DB: db, Dialect: d}, nil
}

// EnsureSchema creates the session table explicitly, before serving traffic.
func (s *SQLStore) EnsureSchema(ctx context.Context) error {
	if err := s.Validate(); err != nil {
		return err
	}
	keyType := "VARCHAR(255)"
	dataType := "TEXT CHECK (json_valid(data))"
	switch s.Dialect {
	case database.Postgres:
		dataType = "JSONB"
	case database.MySQL:
		keyType = "VARCHAR(255) CHARACTER SET ascii COLLATE ascii_bin"
		dataType = "JSON"
	}
	index := ""
	if s.Dialect == database.MySQL {
		index = ", INDEX hypercube_sessions_expiry (expires_at)"
	}
	query := fmt.Sprintf("CREATE TABLE IF NOT EXISTS hypercube_sessions (id %s, session_key %s NOT NULL UNIQUE, data %s NOT NULL, expires_at %s NOT NULL%s)", generatedPrimaryKey(s.Dialect), keyType, dataType, sqltime.Type(s.Dialect), index)
	if s.Dialect == database.MySQL {
		query += " ENGINE=InnoDB"
	}
	_, err := s.DB.ExecContext(ctx, query)
	if err != nil || s.Dialect == database.MySQL {
		return err
	}
	_, err = s.DB.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS hypercube_sessions_expiry ON hypercube_sessions (expires_at)")
	return err
}

// Load reads and decodes an unexpired record.
func (s *SQLStore) Load(ctx context.Context, key string) (Record, error) {
	var body string
	var expiry time.Time
	q := "SELECT data,expires_at FROM hypercube_sessions WHERE session_key = " + s.Dialect.Placeholder(1) + " AND expires_at > " + s.Dialect.Placeholder(2)
	err := s.DB.QueryRowContext(ctx, q, key, sqltime.Value(s.Dialect, s.now())).Scan(&body, sqltime.Scan(&expiry))
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err = json.Unmarshal([]byte(body), &r); err != nil {
		return Record{}, fmt.Errorf("decode SQL session: %w", err)
	}
	r.ExpiresAt = expiry
	return r, nil
}

// Save atomically replaces a record using the selected SQL dialect.
func (s *SQLStore) Save(ctx context.Context, key string, r Record) error {
	r.ExpiresAt = sqltime.Normalize(r.ExpiresAt)
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	q := fmt.Sprintf("INSERT INTO hypercube_sessions (session_key,data,expires_at) VALUES (%s,%s,%s)", s.Dialect.Placeholder(1), s.Dialect.Placeholder(2), s.Dialect.Placeholder(3))
	if s.Dialect == database.MySQL {
		q += " AS incoming ON DUPLICATE KEY UPDATE data=incoming.data, expires_at=incoming.expires_at"
	} else {
		q += " ON CONFLICT (session_key) DO UPDATE SET data=excluded.data, expires_at=excluded.expires_at"
	}
	_, err = s.DB.ExecContext(ctx, q, key, string(b), sqltime.Value(s.Dialect, r.ExpiresAt))
	return err
}

// Delete removes a record; missing keys are successful deletions.
func (s *SQLStore) Delete(ctx context.Context, key string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM hypercube_sessions WHERE session_key = "+s.Dialect.Placeholder(1), key)
	return err
}

// PruneExpired removes expired records without starting a cleanup goroutine.
func (s *SQLStore) PruneExpired(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM hypercube_sessions WHERE expires_at <= "+s.Dialect.Placeholder(1), sqltime.Value(s.Dialect, s.now()))
	return err
}

// now returns the storage clock in UTC at database timestamp precision.
func (s *SQLStore) now() time.Time {
	if s.clock != nil {
		return sqltime.Normalize(s.clock())
	}
	return sqltime.Normalize(time.Now())
}

// Validate checks the database and dialect before provider construction.
func (s *SQLStore) Validate() error {
	if s.DB == nil {
		return fmt.Errorf("%w: %w", ErrInvalidOptions, database.ErrDatabaseRequired)
	}
	return s.Dialect.Validate()
}
