package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/migration"
)

// SQLStore persists auth records using serializable SQL transactions.
type SQLStore struct {
	// DB is the caller-owned connection pool.
	DB *sql.DB
	// Dialect selects placeholders, locking, and upsert syntax.
	Dialect database.Dialect
}

// NewSQLStore validates the database and SQL dialect without migrating the schema.
func NewSQLStore(db *sql.DB, dialect database.Dialect) (*SQLStore, error) {
	if db == nil {
		return nil, fmt.Errorf("auth: database required")
	}
	if err := dialect.Validate(); err != nil {
		return nil, err
	}
	return &SQLStore{db, dialect}, nil
}

// Transact executes a serializable callback with bounded retry of transient conflicts.
func (s *SQLStore) Transact(ctx context.Context, fn func(Repository) error) error {
	for attempt := 0; ; attempt++ {
		err := s.transaction(ctx, fn)
		if err == nil {
			return nil
		}
		if attempt >= 7 || !retryTransaction(err) {
			return err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// transaction executes one transaction attempt and rolls back on failure.
func (s *SQLStore) transaction(ctx context.Context, fn func(Repository) error) (err error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = fn(&sqlRepository{ctx, tx, s.Dialect}); err != nil {
		return err
	}
	return tx.Commit()
}

// retryTransaction recognizes supported serialization and locking conflicts.
func retryTransaction(err error) bool {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState() == "40001" || state.SQLState() == "40P01"
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "database is locked") || strings.Contains(message, "database table is locked") || strings.Contains(message, "error 1213 (40001)")
}

// Cleanup removes expired authentication records and obsolete revocation state.
func (s *SQLStore) Cleanup(ctx context.Context, now time.Time) error {
	return s.Transact(ctx, func(r Repository) error {
		q := r.(*sqlRepository)
		// Used refresh tokens remain until their family's absolute expiry, so reuse
		// remains detectable even after subsequent rotations.
		for _, table := range []string{"tokens", "challenges", "rates"} {
			if _, e := q.exec("DELETE FROM auth_"+table+" WHERE expires_at <= ?", now.UnixMilli()); e != nil {
				return e
			}
		}
		_, e := q.exec("DELETE FROM auth_grants WHERE expires_at <= ?", now.UnixMilli())
		return e
	})
}

// sqlRepository provides record operations within one transaction.
type sqlRepository struct {
	// ctx bounds database calls to the owning operation.
	ctx context.Context
	// tx is the active transaction.
	tx *sql.Tx
	// dialect selects database-specific query syntax.
	dialect database.Dialect
}

// query converts query placeholders for the configured dialect.
func (r *sqlRepository) query(q string) string {
	if r.dialect != database.Postgres {
		return q
	}
	n := 0
	return replacePlaceholders(q, &n)
}

// replacePlaceholders numbers question-mark placeholders for PostgreSQL.
func replacePlaceholders(q string, n *int) string {
	var b strings.Builder
	for _, c := range q {
		if c == '?' {
			*n = *n + 1
			fmt.Fprintf(&b, "$%d", *n)
		} else {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// exec executes a statement using the transaction context.
func (r *sqlRepository) exec(q string, args ...any) (sql.Result, error) {
	return r.tx.ExecContext(r.ctx, r.query(q), args...)
}

// upsert inserts or replaces a record using dialect-specific syntax.
func (r *sqlRepository) upsert(table string, columns []string, values ...any) error {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(columns)), ",")
	q := "INSERT INTO auth_" + table + " (" + strings.Join(columns, ",") + ") VALUES (" + placeholders + ")"
	var assignments []string
	for _, col := range columns[1:] {
		if r.dialect == database.MySQL {
			assignments = append(assignments, col+"=VALUES("+col+")")
		} else {
			assignments = append(assignments, col+"=excluded."+col)
		}
	}
	if r.dialect == database.MySQL {
		q += " ON DUPLICATE KEY UPDATE "
	} else {
		q += " ON CONFLICT (id) DO UPDATE SET "
	}
	q += strings.Join(assignments, ",")
	_, err := r.exec(q, values...)
	return err
}

// notFound maps missing SQL rows to ErrNotFound.
func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// GetUser loads the account by its record ID.
func (r *sqlRepository) GetUser(id string) (User, error) {
	var v User
	var created, updated int64
	var disabled sql.NullInt64
	err := r.tx.QueryRowContext(r.ctx, r.query("SELECT id,created_at,updated_at,disabled_at FROM auth_users WHERE id=?"), id).Scan(&v.ID, &created, &updated, &disabled)
	v.CreatedAt = time.UnixMilli(created).UTC()
	v.UpdatedAt = time.UnixMilli(updated).UTC()
	if disabled.Valid {
		t := time.UnixMilli(disabled.Int64).UTC()
		v.DisabledAt = &t
	}
	return v, notFound(err)
}

// SaveUser persists the account within the transaction.
func (r *sqlRepository) SaveUser(v User) error {
	var disabled any
	if v.DisabledAt != nil {
		disabled = v.DisabledAt.UnixMilli()
	}
	return r.upsert("users", []string{"id", "created_at", "updated_at", "disabled_at"}, v.ID, v.CreatedAt.UnixMilli(), v.UpdatedAt.UnixMilli(), disabled)
}

// GetIdentifier loads the login identifier by its record ID.
func (r *sqlRepository) GetIdentifier(id string) (Identifier, error) {
	var v Identifier
	err := r.tx.QueryRowContext(r.ctx, r.query("SELECT id,user_id,kind,value,verified_at FROM auth_identifiers WHERE id=?"), id).Scan(&v.ID, &v.UserID, &v.Kind, &v.Value, &v.VerifiedAt)
	return v, notFound(err)
}

// SaveIdentifier persists the login identifier within the transaction.
func (r *sqlRepository) SaveIdentifier(v Identifier) error {
	return r.upsert("identifiers", []string{"id", "user_id", "kind", "value", "verified_at"}, v.ID, v.UserID, v.Kind, v.Value, v.VerifiedAt)
}

// Identifiers lists the account's login identifiers.
func (r *sqlRepository) Identifiers(userID string) ([]Identifier, error) {
	rows, e := r.tx.QueryContext(r.ctx, r.query("SELECT id,user_id,kind,value,verified_at FROM auth_identifiers WHERE user_id=? ORDER BY id"), userID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Identifier{}
	for rows.Next() {
		var v Identifier
		if e = rows.Scan(&v.ID, &v.UserID, &v.Kind, &v.Value, &v.VerifiedAt); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// DeleteIdentifier removes the login identifier by its record ID.
func (r *sqlRepository) DeleteIdentifier(id string) error {
	_, e := r.exec("DELETE FROM auth_identifiers WHERE id=?", id)
	return e
}

// GetPassword loads the password hash by its record ID.
func (r *sqlRepository) GetPassword(id string) (Password, error) {
	var v Password
	err := r.tx.QueryRowContext(r.ctx, r.query("SELECT id,hash,updated_at FROM auth_passwords WHERE id=?"), id).Scan(&v.ID, &v.Hash, &v.UpdatedAt)
	return v, notFound(err)
}

// SavePassword persists the password hash within the transaction.
func (r *sqlRepository) SavePassword(v Password) error {
	return r.upsert("passwords", []string{"id", "hash", "updated_at"}, v.ID, v.Hash, v.UpdatedAt)
}

// GetExternal loads the external provider binding by its record ID.
func (r *sqlRepository) GetExternal(id string) (ExternalAccount, error) {
	var v ExternalAccount
	err := r.tx.QueryRowContext(r.ctx, r.query("SELECT id,user_id,provider,issuer,subject FROM auth_external_accounts WHERE id=?"), id).Scan(&v.ID, &v.UserID, &v.Provider, &v.Issuer, &v.Subject)
	return v, notFound(err)
}

// SaveExternal persists the external provider binding within the transaction.
func (r *sqlRepository) SaveExternal(v ExternalAccount) error {
	return r.upsert("external_accounts", []string{"id", "user_id", "provider", "issuer", "subject"}, v.ID, v.UserID, v.Provider, v.Issuer, v.Subject)
}

// Externals lists the account's external provider bindings.
func (r *sqlRepository) Externals(userID string) ([]ExternalAccount, error) {
	rows, e := r.tx.QueryContext(r.ctx, r.query("SELECT id,user_id,provider,issuer,subject FROM auth_external_accounts WHERE user_id=? ORDER BY id"), userID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []ExternalAccount{}
	for rows.Next() {
		var v ExternalAccount
		if e = rows.Scan(&v.ID, &v.UserID, &v.Provider, &v.Issuer, &v.Subject); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// DeleteExternal removes the external provider binding by its record ID.
func (r *sqlRepository) DeleteExternal(id string) error {
	_, e := r.exec("DELETE FROM auth_external_accounts WHERE id=?", id)
	return e
}

// GetFactor loads the TOTP factor by its record ID.
func (r *sqlRepository) GetFactor(id string) (Factor, error) {
	var v Factor
	err := r.tx.QueryRowContext(r.ctx, r.query("SELECT id,secret,confirmed,last_step FROM auth_factors WHERE id=?"), id).Scan(&v.ID, &v.Secret, &v.Confirmed, &v.LastStep)
	return v, notFound(err)
}

// SaveFactor persists the TOTP factor within the transaction.
func (r *sqlRepository) SaveFactor(v Factor) error {
	return r.upsert("factors", []string{"id", "secret", "confirmed", "last_step"}, v.ID, v.Secret, v.Confirmed, v.LastStep)
}

// DeleteFactor removes the TOTP factor by its record ID.
func (r *sqlRepository) DeleteFactor(id string) error {
	_, e := r.exec("DELETE FROM auth_factors WHERE id=?", id)
	return e
}

// GetRecovery loads the recovery-code digest by its record ID.
func (r *sqlRepository) GetRecovery(id string) (RecoveryCode, error) {
	var v RecoveryCode
	err := r.tx.QueryRowContext(r.ctx, r.query("SELECT id,user_id FROM auth_recovery_codes WHERE id=?"), id).Scan(&v.ID, &v.UserID)
	return v, notFound(err)
}

// SaveRecovery persists the recovery-code digest within the transaction.
func (r *sqlRepository) SaveRecovery(v RecoveryCode) error {
	return r.upsert("recovery_codes", []string{"id", "user_id"}, v.ID, v.UserID)
}

// DeleteRecovery removes the recovery-code digest by its record ID.
func (r *sqlRepository) DeleteRecovery(id string) error {
	_, e := r.exec("DELETE FROM auth_recovery_codes WHERE id=?", id)
	return e
}

// GetGrant loads the authentication grant by its record ID.
func (r *sqlRepository) GetGrant(id string) (Grant, error) {
	var v Grant
	err := r.tx.QueryRowContext(r.ctx, r.query("SELECT id,user_id,kind,method,created_at,authenticated_at,mfa_at,expires_at,revoked_at FROM auth_grants WHERE id=?"), id).Scan(&v.ID, &v.UserID, &v.Kind, &v.Method, &v.CreatedAt, &v.AuthenticatedAt, &v.MFAAt, &v.ExpiresAt, &v.RevokedAt)
	return v, notFound(err)
}

// SaveGrant persists the authentication grant within the transaction.
func (r *sqlRepository) SaveGrant(v Grant) error {
	return r.upsert("grants", []string{"id", "user_id", "kind", "method", "created_at", "authenticated_at", "mfa_at", "expires_at", "revoked_at"}, v.ID, v.UserID, v.Kind, v.Method, v.CreatedAt, v.AuthenticatedAt, v.MFAAt, v.ExpiresAt, v.RevokedAt)
}

// Grants lists the account's authentication grants.
func (r *sqlRepository) Grants(userID string) ([]Grant, error) {
	rows, e := r.tx.QueryContext(r.ctx, r.query("SELECT id,user_id,kind,method,created_at,authenticated_at,mfa_at,expires_at,revoked_at FROM auth_grants WHERE user_id=? ORDER BY id"), userID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var v Grant
		if e = rows.Scan(&v.ID, &v.UserID, &v.Kind, &v.Method, &v.CreatedAt, &v.AuthenticatedAt, &v.MFAAt, &v.ExpiresAt, &v.RevokedAt); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetToken loads the token digest by its record ID.
func (r *sqlRepository) GetToken(id string) (Token, error) {
	var v Token
	err := r.tx.QueryRowContext(r.ctx, r.query("SELECT id,grant_id,kind,expires_at,used_at FROM auth_tokens WHERE id=?"), id).Scan(&v.ID, &v.GrantID, &v.Kind, &v.ExpiresAt, &v.UsedAt)
	return v, notFound(err)
}

// SaveToken persists the token digest within the transaction.
func (r *sqlRepository) SaveToken(v Token) error {
	return r.upsert("tokens", []string{"id", "grant_id", "kind", "expires_at", "used_at"}, v.ID, v.GrantID, v.Kind, v.ExpiresAt, v.UsedAt)
}

// GetChallenge loads the authentication challenge by its record ID.
func (r *sqlRepository) GetChallenge(id string) (Challenge, error) {
	var v Challenge
	err := r.tx.QueryRowContext(r.ctx, r.query("SELECT id,purpose,user_id,secret_hash,payload,expires_at,attempts FROM auth_challenges WHERE id=?"), id).Scan(&v.ID, &v.Purpose, &v.UserID, &v.SecretHash, &v.Payload, &v.ExpiresAt, &v.Attempts)
	return v, notFound(err)
}

// SaveChallenge persists the authentication challenge within the transaction.
func (r *sqlRepository) SaveChallenge(v Challenge) error {
	return r.upsert("challenges", []string{"id", "purpose", "user_id", "secret_hash", "payload", "expires_at", "attempts"}, v.ID, v.Purpose, v.UserID, v.SecretHash, v.Payload, v.ExpiresAt, v.Attempts)
}

// DeleteChallenge removes the authentication challenge by its record ID.
func (r *sqlRepository) DeleteChallenge(id string) error {
	_, e := r.exec("DELETE FROM auth_challenges WHERE id=?", id)
	return e
}

// GetRate loads the rate bucket by its record ID.
func (r *sqlRepository) GetRate(id string) (RateBucket, error) {
	var v RateBucket
	err := r.tx.QueryRowContext(r.ctx, r.query("SELECT id,attempt_count,expires_at FROM auth_rates WHERE id=?"), id).Scan(&v.ID, &v.Count, &v.ExpiresAt)
	return v, notFound(err)
}

// SaveRate persists the rate bucket within the transaction.
func (r *sqlRepository) SaveRate(v RateBucket) error {
	return r.upsert("rates", []string{"id", "attempt_count", "expires_at"}, v.ID, v.Count, v.ExpiresAt)
}

// DeleteRecoveries removes all recovery codes owned by an account.
func (r *sqlRepository) DeleteRecoveries(userID string) error {
	_, e := r.exec("DELETE FROM auth_recovery_codes WHERE user_id=?", userID)
	return e
}

// DeleteChallenges removes all pending challenges owned by an account.
func (r *sqlRepository) DeleteChallenges(userID string) error {
	_, e := r.exec("DELETE FROM auth_challenges WHERE user_id=?", userID)
	return e
}

// Migrations always returns the same schema regardless of feature flags.
func Migrations(d database.Dialect) ([]*migration.Migration, error) {
	if e := d.Validate(); e != nil {
		return nil, e
	}
	up := []string{
		"CREATE TABLE auth_users (id VARCHAR(36) PRIMARY KEY, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, disabled_at BIGINT NULL)",
		"CREATE TABLE auth_identifiers (id VARCHAR(64) PRIMARY KEY, user_id VARCHAR(36) NOT NULL, kind VARCHAR(16) NOT NULL, value VARCHAR(320) NOT NULL, verified_at BIGINT NOT NULL, FOREIGN KEY (user_id) REFERENCES auth_users(id))",
		"CREATE INDEX auth_identifiers_user_idx ON auth_identifiers (user_id)",
		"CREATE TABLE auth_passwords (id VARCHAR(36) PRIMARY KEY, hash TEXT NOT NULL, updated_at BIGINT NOT NULL, FOREIGN KEY (id) REFERENCES auth_users(id))",
		"CREATE TABLE auth_external_accounts (id VARCHAR(64) PRIMARY KEY, user_id VARCHAR(36) NOT NULL, provider VARCHAR(128) NOT NULL, issuer TEXT NOT NULL, subject TEXT NOT NULL, FOREIGN KEY (user_id) REFERENCES auth_users(id))",
		"CREATE INDEX auth_external_accounts_user_idx ON auth_external_accounts (user_id)",
		"CREATE TABLE auth_factors (id VARCHAR(36) PRIMARY KEY, secret TEXT NOT NULL, confirmed BOOLEAN NOT NULL, last_step BIGINT NOT NULL, FOREIGN KEY (id) REFERENCES auth_users(id))",
		"CREATE TABLE auth_recovery_codes (id VARCHAR(64) PRIMARY KEY, user_id VARCHAR(36) NOT NULL, FOREIGN KEY (user_id) REFERENCES auth_users(id))",
		"CREATE INDEX auth_recovery_codes_user_idx ON auth_recovery_codes (user_id)",
		"CREATE TABLE auth_grants (id VARCHAR(64) PRIMARY KEY, user_id VARCHAR(36) NOT NULL, kind VARCHAR(16) NOT NULL, method VARCHAR(128) NOT NULL, created_at BIGINT NOT NULL, authenticated_at BIGINT NOT NULL, mfa_at BIGINT NOT NULL, expires_at BIGINT NOT NULL, revoked_at BIGINT NOT NULL, FOREIGN KEY (user_id) REFERENCES auth_users(id))",
		"CREATE INDEX auth_grants_user_idx ON auth_grants (user_id)",
		"CREATE INDEX auth_grants_expiry_idx ON auth_grants (expires_at)",
		"CREATE TABLE auth_tokens (id VARCHAR(64) PRIMARY KEY, grant_id VARCHAR(64) NOT NULL, kind VARCHAR(16) NOT NULL, expires_at BIGINT NOT NULL, used_at BIGINT NOT NULL, FOREIGN KEY (grant_id) REFERENCES auth_grants(id))",
		"CREATE INDEX auth_tokens_expiry_idx ON auth_tokens (expires_at)",
		"CREATE TABLE auth_challenges (id VARCHAR(64) PRIMARY KEY, purpose VARCHAR(32) NOT NULL, user_id VARCHAR(36) NOT NULL, secret_hash VARCHAR(128) NOT NULL, payload TEXT NOT NULL, expires_at BIGINT NOT NULL, attempts INTEGER NOT NULL)",
		"CREATE INDEX auth_challenges_user_idx ON auth_challenges (user_id)",
		"CREATE INDEX auth_challenges_expiry_idx ON auth_challenges (expires_at)",
		"CREATE TABLE auth_rates (id VARCHAR(64) PRIMARY KEY, attempt_count INTEGER NOT NULL, expires_at BIGINT NOT NULL)",
		"CREATE INDEX auth_rates_expiry_idx ON auth_rates (expires_at)",
	}
	if d == database.MySQL {
		for i, statement := range up {
			if strings.HasPrefix(statement, "CREATE TABLE ") {
				up[i] += " ENGINE=InnoDB DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_bin"
			}
		}
	}
	down := []string{"DROP TABLE auth_rates", "DROP TABLE auth_challenges", "DROP TABLE auth_tokens", "DROP TABLE auth_grants", "DROP TABLE auth_recovery_codes", "DROP TABLE auth_factors", "DROP TABLE auth_external_accounts", "DROP TABLE auth_passwords", "DROP TABLE auth_identifiers", "DROP TABLE auth_users"}
	return []*migration.Migration{{MigrationName: "001_auth", Up: up, Down: down}}, nil
}
