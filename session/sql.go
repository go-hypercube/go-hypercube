package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
)

// SQLStore stores JSON records in hypercube_sessions with an indexed expiry.
type SQLStore struct {
	// DB is caller-owned.
	DB *sql.DB
	// Dialect selects SQL placeholders and upsert syntax.
	Dialect database.Dialect
}

// NewSQLStore validates dependencies without changing the database schema.
func NewSQLStore(db *sql.DB, d database.Dialect) (*SQLStore, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: database required", ErrInvalidOptions)
	}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return &SQLStore{db, d}, nil
}

// EnsureSchema creates the session table explicitly, before serving traffic.
func (s *SQLStore) EnsureSchema(ctx context.Context) error {
	keyType := "VARCHAR(255)"
	dataType := "TEXT"
	if s.Dialect == database.MySQL {
		keyType = "VARCHAR(255) CHARACTER SET ascii COLLATE ascii_bin"
		dataType = "LONGTEXT"
	}
	index := ""
	if s.Dialect == database.MySQL {
		index = ", INDEX hypercube_sessions_expiry (expires_at)"
	}
	query := fmt.Sprintf("CREATE TABLE IF NOT EXISTS hypercube_sessions (session_key %s PRIMARY KEY, data %s NOT NULL, expires_at BIGINT NOT NULL%s)", keyType, dataType, index)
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
	q := "SELECT data FROM hypercube_sessions WHERE session_key = " + s.Dialect.Placeholder(1) + " AND expires_at > " + s.Dialect.Placeholder(2)
	err := s.DB.QueryRowContext(ctx, q, key, time.Now().UnixMilli()).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	var r Record
	err = json.Unmarshal([]byte(body), &r)
	return r, err
}

// Save atomically replaces a record using the selected SQL dialect.
func (s *SQLStore) Save(ctx context.Context, key string, r Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	q := fmt.Sprintf("INSERT INTO hypercube_sessions (session_key,data,expires_at) VALUES (%s,%s,%s)", s.Dialect.Placeholder(1), s.Dialect.Placeholder(2), s.Dialect.Placeholder(3))
	if s.Dialect == database.MySQL {
		q += " ON DUPLICATE KEY UPDATE data=VALUES(data), expires_at=VALUES(expires_at)"
	} else {
		q += " ON CONFLICT (session_key) DO UPDATE SET data=excluded.data, expires_at=excluded.expires_at"
	}
	_, err = s.DB.ExecContext(ctx, q, key, string(b), r.ExpiresAt.UnixMilli())
	return err
}

// Delete removes a record; missing keys are successful deletions.
func (s *SQLStore) Delete(ctx context.Context, key string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM hypercube_sessions WHERE session_key = "+s.Dialect.Placeholder(1), key)
	return err
}

// PruneExpired removes expired records without starting a cleanup goroutine.
func (s *SQLStore) PruneExpired(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM hypercube_sessions WHERE expires_at <= "+s.Dialect.Placeholder(1), time.Now().UnixMilli())
	return err
}

// Validate checks the database and dialect before provider construction.
func (s *SQLStore) Validate() error {
	if s.DB == nil {
		return fmt.Errorf("%w: database required", ErrInvalidOptions)
	}
	return s.Dialect.Validate()
}
