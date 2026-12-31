// Package outbox provides encrypted transactional SQL-to-queue delivery intent.
package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/queue"
)

// Public failure categories expose no supplied data.
var (
	ErrInvalidOptions      = errors.New("invalid outbox options")
	ErrTransactionRequired = errors.New("outbox requires a SQL transaction")
	ErrUnavailable         = errors.New("outbox unavailable")
	ErrLeaseLost           = errors.New("outbox lease lost")
	ErrInvalidIntent       = errors.New("invalid outbox intent")
)

// Store borrows a database and immutable keyring; it owns no background work.
type Store struct {
	// db must also contain the business changes written by Add's transaction.
	db *sql.DB
	// dialect selects private SQL syntax.
	dialect database.Dialect
	// scope isolates applications sharing the table.
	scope string
	// protector authenticates complete intents.
	protector *payload.Protector
}

// Record is metadata safe to inspect without decrypting an intent.
type Record struct {
	// ID is the stable queue message ID.
	ID string
	// State is pending, leased, sent, or blocked.
	State string
	// Attempts counts claims, including abandoned claims.
	Attempts int64
	// Reason is a framework-owned diagnostic classification.
	Reason string
}

// intent is the versioned encrypted snapshot, excluding delivery-owned state.
type intent struct {
	// Version identifies the serialized representation.
	Version int
	// Message is the immutable message prepared before business commit.
	Message *queue.Message
	// QueueName preserves arbitrary routing bytes through JSON.
	QueueName []byte
	// Namespace preserves arbitrary registration bytes.
	Namespace []byte
	// JobName preserves arbitrary handler-name bytes.
	JobName []byte
}

// New validates configuration without I/O. The caller owns db and persistent keys.
func New(db *sql.DB, dialect database.Dialect, scope string, p *payload.Protector) (*Store, error) {
	if db == nil || strings.TrimSpace(scope) == "" || len(scope) > 191 || !p.Enabled() {
		return nil, ErrInvalidOptions
	}
	if err := dialect.Validate(); err != nil {
		return nil, err
	}
	return &Store{db: db, dialect: dialect, scope: scope, protector: p}, nil
}

// Matches reports whether the store borrows this exact pool and dialect.
func (s *Store) Matches(db *sql.DB, d database.Dialect) bool {
	return s != nil && s.db == db && s.dialect == d
}

// Migrate explicitly creates the current schema; it never erases existing data.
func (s *Store) Migrate(ctx context.Context) error {
	identity, blob := "INTEGER PRIMARY KEY AUTOINCREMENT", "BLOB"
	if s.dialect == database.Postgres {
		identity, blob = "BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY", "BYTEA"
	}
	if s.dialect == database.MySQL {
		identity, blob = "BIGINT AUTO_INCREMENT PRIMARY KEY", "LONGBLOB"
	}
	ddl := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS hypercube_outbox (
 id %s, scope VARCHAR(191) NOT NULL, message_id VARCHAR(36) NOT NULL,
 intent %s NOT NULL, state VARCHAR(16) NOT NULL, attempts BIGINT NOT NULL,
 next_at BIGINT NOT NULL, lease_token VARCHAR(64) NOT NULL, lease_until BIGINT NOT NULL,
 created_at BIGINT NOT NULL, sent_at BIGINT NOT NULL, reason VARCHAR(32) NOT NULL,
 UNIQUE(scope,message_id))`, identity, blob)
	if s.dialect == database.MySQL {
		ddl += " ENGINE=InnoDB"
		ddl = strings.ReplaceAll(ddl, "VARCHAR(191)", "VARBINARY(191)")
		ddl = strings.ReplaceAll(ddl, "VARCHAR(36)", "VARBINARY(36)")
	}
	if _, err := s.db.ExecContext(ctx, ddl); err != nil {
		return safe("outbox migration failed", err)
	}
	// Index existence is portable through metadata checks rather than destructive DDL.
	if s.dialect == database.MySQL {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='hypercube_outbox' AND index_name='hypercube_outbox_ready'`).Scan(&n); err != nil {
			return safe("outbox index lookup failed", err)
		}
		if n > 0 {
			return nil
		}
		_, err := s.db.ExecContext(ctx, `CREATE INDEX hypercube_outbox_ready ON hypercube_outbox(scope,state,next_at,lease_until)`)
		return safe("outbox index creation failed", err)
	}
	_, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS hypercube_outbox_ready ON hypercube_outbox(scope,state,next_at,lease_until)`)
	return safe("outbox index creation failed", err)
}

// Add writes encrypted intent using tx without settling it. tx must target this store's database.
func (s *Store) Add(ctx context.Context, tx *sql.Tx, msg *queue.Message) error {
	if tx == nil {
		return ErrTransactionRequired
	}
	if msg == nil || msg.ID == "" || len(msg.ID) > 36 || msg.QueueName == "" || msg.JobName == "" || msg.Delay < 0 || msg.VisibilityTimeout < 0 {
		return ErrInvalidIntent
	}
	copyMsg := *msg
	copyMsg.DriverData = nil
	copyMsg.Attempt = 0
	snapshot := intent{Version: 1, Message: &copyMsg, QueueName: []byte(msg.QueueName), Namespace: []byte(msg.Namespace), JobName: []byte(msg.JobName)}
	copyMsg.QueueName = ""
	copyMsg.Namespace = ""
	copyMsg.JobName = ""
	b, err := json.Marshal(snapshot)
	if err != nil {
		return safe("outbox encoding failed", err)
	}
	sealed, err := s.protector.SealIntent(ctx, s.scope, msg.ID, b)
	if err != nil {
		return safe("outbox protection failed", err)
	}
	now := s.dialect.NowMicros()
	_, err = tx.ExecContext(ctx, s.dialect.Bind(`INSERT INTO hypercube_outbox(scope,message_id,intent,state,attempts,next_at,lease_token,lease_until,created_at,sent_at,reason) VALUES (?,?,?,'pending',0,`+now+`,'',0,`+now+`,0,'')`), s.scope, msg.ID, sealed)
	return safe("outbox insert failed", err)
}

// Lookup returns metadata without revealing message contents.
func (s *Store) Lookup(ctx context.Context, id string) (Record, error) {
	var r Record
	err := s.db.QueryRowContext(ctx, s.dialect.Bind(`SELECT message_id,state,attempts,reason FROM hypercube_outbox WHERE scope=? AND message_id=?`), s.scope, id).Scan(&r.ID, &r.State, &r.Attempts, &r.Reason)
	return r, safe("outbox lookup failed", err)
}

// Retry makes a blocked record eligible again after its configuration has been repaired.
func (s *Store) Retry(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, s.dialect.Bind(`UPDATE hypercube_outbox SET state='pending',reason='',next_at=`+s.dialect.NowMicros()+` WHERE scope=? AND message_id=? AND state='blocked'`), s.scope, id)
	if err != nil {
		return safe("outbox retry failed", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return safe("outbox retry result failed", err)
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	return nil
}

// PruneSent deletes at most limit acknowledged records older than before.
func (s *Store) PruneSent(ctx context.Context, before time.Time, limit int) (int64, error) {
	if limit <= 0 {
		return 0, ErrInvalidOptions
	}
	// The derived table also permits selecting from the deletion target on MySQL.
	q := `DELETE FROM hypercube_outbox WHERE scope=? AND id IN (SELECT id FROM (SELECT id FROM hypercube_outbox WHERE scope=? AND state='sent' AND sent_at<? ORDER BY id LIMIT ?) AS expired)`
	r, err := s.db.ExecContext(ctx, s.dialect.Bind(q), s.scope, s.scope, before.UnixMicro(), limit)
	if err != nil {
		return 0, safe("outbox pruning failed", err)
	}
	n, err := r.RowsAffected()
	return n, safe("outbox pruning result failed", err)
}

// diagnostic preserves identity without exposing external error descriptions.
type diagnostic struct {
	// description is a fixed framework string.
	description string
	// cause preserves errors.Is and errors.As support.
	cause error
}

// Error returns a fixed safe description.
func (e *diagnostic) Error() string { return e.description }

// Unwrap exposes the underlying error for programmatic inspection.
func (e *diagnostic) Unwrap() error { return e.cause }

// ObservationMessage prevents observers from using collaborator diagnostics.
func (e *diagnostic) ObservationMessage() string { return e.description }

// safe wraps an external failure without formatting its contents.
func safe(description string, err error) error {
	if err == nil {
		return nil
	}
	return &diagnostic{description: description, cause: err}
}

// Stats summarizes retained state without exposing intents.
type Stats struct {
	// Pending counts records waiting for a claim.
	Pending int64
	// Leased counts records reserved by consumers, including expired leases.
	Leased int64
	// Blocked counts records requiring repair and explicit retry.
	Blocked int64
	// Sent counts acknowledged records eligible for administrative pruning.
	Sent int64
	// OldestPending is the creation time of the oldest unacknowledged record, or zero.
	OldestPending time.Time
}

// Stats reports backlog counts and age without decrypting stored records.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var result Stats
	var oldest sql.NullInt64
	err := s.db.QueryRowContext(ctx, s.dialect.Bind(`SELECT COALESCE(SUM(CASE WHEN state='pending' THEN 1 ELSE 0 END),0),COALESCE(SUM(CASE WHEN state='leased' THEN 1 ELSE 0 END),0),COALESCE(SUM(CASE WHEN state='blocked' THEN 1 ELSE 0 END),0),COALESCE(SUM(CASE WHEN state='sent' THEN 1 ELSE 0 END),0),MIN(CASE WHEN state<>'sent' THEN created_at ELSE NULL END) FROM hypercube_outbox WHERE scope=?`), s.scope).Scan(&result.Pending, &result.Leased, &result.Blocked, &result.Sent, &oldest)
	if oldest.Valid {
		result.OldestPending = time.UnixMicro(oldest.Int64)
	}
	return result, safe("outbox statistics failed", err)
}
