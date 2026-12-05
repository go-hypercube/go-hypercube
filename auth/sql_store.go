package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/internal/sqltime"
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
			if _, e := q.exec("DELETE FROM auth_"+table+" WHERE expires_at <= "+q.dialect.Placeholder(1), sqltime.Value(q.dialect, now)); e != nil {
				return e
			}
		}
		_, e := q.exec("DELETE FROM auth_grants WHERE expires_at <= "+q.dialect.Placeholder(1), sqltime.Value(q.dialect, now))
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

// exec executes a statement using the transaction context.
func (r *sqlRepository) exec(q string, args ...any) (sql.Result, error) {
	return r.tx.ExecContext(r.ctx, q, args...)
}

// upsert inserts or replaces a record using dialect-specific syntax.
func (r *sqlRepository) upsert(table string, columns []string, values ...any) error {
	placeholders := make([]string, len(columns))
	for i := range columns {
		placeholders[i] = r.dialect.Placeholder(i + 1)
		switch v := values[i].(type) {
		case time.Time:
			values[i] = sqltime.Value(r.dialect, v)
		case *time.Time:
			values[i] = sqltime.OptionalValue(r.dialect, v)
		}
	}
	q := "INSERT INTO auth_" + table + " (" + strings.Join(columns, ",") + ") VALUES (" + strings.Join(placeholders, ",") + ")"
	var assignments []string
	for _, col := range columns[1:] {
		if r.dialect == database.MySQL {
			assignments = append(assignments, col+"=incoming."+col)
		} else {
			assignments = append(assignments, col+"=excluded."+col)
		}
	}
	if r.dialect == database.MySQL {
		q += " AS incoming ON DUPLICATE KEY UPDATE "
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
	err := r.tx.QueryRowContext(r.ctx, "SELECT id,created_at,updated_at,disabled_at FROM auth_users WHERE id="+r.dialect.Placeholder(1), id).Scan(&v.ID, sqltime.Scan(&v.CreatedAt), sqltime.Scan(&v.UpdatedAt), sqltime.ScanOptional(&v.DisabledAt))
	return v, notFound(err)
}

// SaveUser persists the account within the transaction.
func (r *sqlRepository) SaveUser(v User) error {
	return r.upsert("users", []string{"id", "created_at", "updated_at", "disabled_at"}, v.ID, v.CreatedAt, v.UpdatedAt, v.DisabledAt)
}

// GetIdentifier loads the login identifier by its record ID.
func (r *sqlRepository) GetIdentifier(id string) (Identifier, error) {
	var v Identifier
	err := r.tx.QueryRowContext(r.ctx, "SELECT id,user_id,kind,value,verified_at FROM auth_identifiers WHERE id="+r.dialect.Placeholder(1), id).Scan(&v.ID, &v.UserID, &v.Kind, &v.Value, sqltime.ScanOptional(&v.VerifiedAt))
	return v, notFound(err)
}

// SaveIdentifier persists the login identifier within the transaction.
func (r *sqlRepository) SaveIdentifier(v Identifier) error {
	return r.upsert("identifiers", []string{"id", "user_id", "kind", "value", "verified_at"}, v.ID, v.UserID, v.Kind, v.Value, v.VerifiedAt)
}

// Identifiers lists the account's login identifiers.
func (r *sqlRepository) Identifiers(userID string) ([]Identifier, error) {
	rows, e := r.tx.QueryContext(r.ctx, "SELECT id,user_id,kind,value,verified_at FROM auth_identifiers WHERE user_id="+r.dialect.Placeholder(1)+" ORDER BY id", userID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Identifier{}
	for rows.Next() {
		var v Identifier
		if e = rows.Scan(&v.ID, &v.UserID, &v.Kind, &v.Value, sqltime.ScanOptional(&v.VerifiedAt)); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// DeleteIdentifier removes the login identifier by its record ID.
func (r *sqlRepository) DeleteIdentifier(id string) error {
	_, e := r.exec("DELETE FROM auth_identifiers WHERE id="+r.dialect.Placeholder(1), id)
	return e
}

// GetPassword loads the password hash by its record ID.
func (r *sqlRepository) GetPassword(id string) (Password, error) {
	var v Password
	err := r.tx.QueryRowContext(r.ctx, "SELECT id,hash,updated_at FROM auth_passwords WHERE id="+r.dialect.Placeholder(1), id).Scan(&v.ID, &v.Hash, sqltime.Scan(&v.UpdatedAt))
	return v, notFound(err)
}

// SavePassword persists the password hash within the transaction.
func (r *sqlRepository) SavePassword(v Password) error {
	return r.upsert("passwords", []string{"id", "hash", "updated_at"}, v.ID, v.Hash, v.UpdatedAt)
}

// GetExternal loads the external provider binding by its record ID.
func (r *sqlRepository) GetExternal(id string) (ExternalAccount, error) {
	var v ExternalAccount
	err := r.tx.QueryRowContext(r.ctx, "SELECT id,user_id,provider,issuer,subject FROM auth_external_accounts WHERE id="+r.dialect.Placeholder(1), id).Scan(&v.ID, &v.UserID, &v.Provider, &v.Issuer, &v.Subject)
	return v, notFound(err)
}

// SaveExternal persists the external provider binding within the transaction.
func (r *sqlRepository) SaveExternal(v ExternalAccount) error {
	return r.upsert("external_accounts", []string{"id", "user_id", "provider", "issuer", "subject"}, v.ID, v.UserID, v.Provider, v.Issuer, v.Subject)
}

// Externals lists the account's external provider bindings.
func (r *sqlRepository) Externals(userID string) ([]ExternalAccount, error) {
	rows, e := r.tx.QueryContext(r.ctx, "SELECT id,user_id,provider,issuer,subject FROM auth_external_accounts WHERE user_id="+r.dialect.Placeholder(1)+" ORDER BY id", userID)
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
	_, e := r.exec("DELETE FROM auth_external_accounts WHERE id="+r.dialect.Placeholder(1), id)
	return e
}

// GetFactor loads the TOTP factor by its record ID.
func (r *sqlRepository) GetFactor(id string) (Factor, error) {
	var v Factor
	err := r.tx.QueryRowContext(r.ctx, "SELECT id,secret,confirmed,last_step FROM auth_factors WHERE id="+r.dialect.Placeholder(1), id).Scan(&v.ID, &v.Secret, &v.Confirmed, &v.LastStep)
	return v, notFound(err)
}

// SaveFactor persists the TOTP factor within the transaction.
func (r *sqlRepository) SaveFactor(v Factor) error {
	return r.upsert("factors", []string{"id", "secret", "confirmed", "last_step"}, v.ID, v.Secret, v.Confirmed, v.LastStep)
}

// DeleteFactor removes the TOTP factor by its record ID.
func (r *sqlRepository) DeleteFactor(id string) error {
	_, e := r.exec("DELETE FROM auth_factors WHERE id="+r.dialect.Placeholder(1), id)
	return e
}

// GetRecovery loads the recovery-code digest by its record ID.
func (r *sqlRepository) GetRecovery(id string) (RecoveryCode, error) {
	var v RecoveryCode
	err := r.tx.QueryRowContext(r.ctx, "SELECT id,user_id FROM auth_recovery_codes WHERE id="+r.dialect.Placeholder(1), id).Scan(&v.ID, &v.UserID)
	return v, notFound(err)
}

// SaveRecovery persists the recovery-code digest within the transaction.
func (r *sqlRepository) SaveRecovery(v RecoveryCode) error {
	return r.upsert("recovery_codes", []string{"id", "user_id"}, v.ID, v.UserID)
}

// DeleteRecovery removes the recovery-code digest by its record ID.
func (r *sqlRepository) DeleteRecovery(id string) error {
	_, e := r.exec("DELETE FROM auth_recovery_codes WHERE id="+r.dialect.Placeholder(1), id)
	return e
}

// GetGrant loads the authentication grant by its record ID.
func (r *sqlRepository) GetGrant(id string) (Grant, error) {
	var v Grant
	err := r.tx.QueryRowContext(r.ctx, "SELECT id,user_id,kind,method,created_at,authenticated_at,mfa_at,expires_at,revoked_at FROM auth_grants WHERE id="+r.dialect.Placeholder(1), id).Scan(&v.ID, &v.UserID, &v.Kind, &v.Method, sqltime.Scan(&v.CreatedAt), sqltime.Scan(&v.AuthenticatedAt), sqltime.ScanOptional(&v.MFAAt), sqltime.Scan(&v.ExpiresAt), sqltime.ScanOptional(&v.RevokedAt))
	return v, notFound(err)
}

// SaveGrant persists the authentication grant within the transaction.
func (r *sqlRepository) SaveGrant(v Grant) error {
	return r.upsert("grants", []string{"id", "user_id", "kind", "method", "created_at", "authenticated_at", "mfa_at", "expires_at", "revoked_at"}, v.ID, v.UserID, v.Kind, v.Method, v.CreatedAt, v.AuthenticatedAt, v.MFAAt, v.ExpiresAt, v.RevokedAt)
}

// Grants lists the account's authentication grants.
func (r *sqlRepository) Grants(userID string) ([]Grant, error) {
	rows, e := r.tx.QueryContext(r.ctx, "SELECT id,user_id,kind,method,created_at,authenticated_at,mfa_at,expires_at,revoked_at FROM auth_grants WHERE user_id="+r.dialect.Placeholder(1)+" ORDER BY id", userID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var v Grant
		if e = rows.Scan(&v.ID, &v.UserID, &v.Kind, &v.Method, sqltime.Scan(&v.CreatedAt), sqltime.Scan(&v.AuthenticatedAt), sqltime.ScanOptional(&v.MFAAt), sqltime.Scan(&v.ExpiresAt), sqltime.ScanOptional(&v.RevokedAt)); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetToken loads the token digest by its record ID.
func (r *sqlRepository) GetToken(id string) (Token, error) {
	var v Token
	err := r.tx.QueryRowContext(r.ctx, "SELECT id,grant_id,kind,expires_at,used_at FROM auth_tokens WHERE id="+r.dialect.Placeholder(1), id).Scan(&v.ID, &v.GrantID, &v.Kind, sqltime.Scan(&v.ExpiresAt), sqltime.ScanOptional(&v.UsedAt))
	return v, notFound(err)
}

// SaveToken persists the token digest within the transaction.
func (r *sqlRepository) SaveToken(v Token) error {
	return r.upsert("tokens", []string{"id", "grant_id", "kind", "expires_at", "used_at"}, v.ID, v.GrantID, v.Kind, v.ExpiresAt, v.UsedAt)
}

// GetChallenge loads the authentication challenge by its record ID.
func (r *sqlRepository) GetChallenge(id string) (Challenge, error) {
	var v Challenge
	var userID sql.NullString
	err := r.tx.QueryRowContext(r.ctx, "SELECT id,purpose,user_id,secret_hash,payload,expires_at,attempts FROM auth_challenges WHERE id="+r.dialect.Placeholder(1), id).Scan(&v.ID, &v.Purpose, &userID, &v.SecretHash, &v.Payload, sqltime.Scan(&v.ExpiresAt), &v.Attempts)
	v.UserID = userID.String
	return v, notFound(err)
}

// SaveChallenge persists the authentication challenge within the transaction.
func (r *sqlRepository) SaveChallenge(v Challenge) error {
	return r.upsert("challenges", []string{"id", "purpose", "user_id", "secret_hash", "payload", "expires_at", "attempts"}, v.ID, v.Purpose, sql.NullString{String: v.UserID, Valid: v.UserID != ""}, v.SecretHash, v.Payload, v.ExpiresAt, v.Attempts)
}

// DeleteChallenge removes the authentication challenge by its record ID.
func (r *sqlRepository) DeleteChallenge(id string) error {
	_, e := r.exec("DELETE FROM auth_challenges WHERE id="+r.dialect.Placeholder(1), id)
	return e
}

// GetRate loads the rate bucket by its record ID.
func (r *sqlRepository) GetRate(id string) (RateBucket, error) {
	var v RateBucket
	err := r.tx.QueryRowContext(r.ctx, "SELECT id,attempt_count,expires_at FROM auth_rates WHERE id="+r.dialect.Placeholder(1), id).Scan(&v.ID, &v.Count, sqltime.Scan(&v.ExpiresAt))
	return v, notFound(err)
}

// SaveRate persists the rate bucket within the transaction.
func (r *sqlRepository) SaveRate(v RateBucket) error {
	return r.upsert("rates", []string{"id", "attempt_count", "expires_at"}, v.ID, v.Count, v.ExpiresAt)
}

// DeleteRecoveries removes all recovery codes owned by an account.
func (r *sqlRepository) DeleteRecoveries(userID string) error {
	_, e := r.exec("DELETE FROM auth_recovery_codes WHERE user_id="+r.dialect.Placeholder(1), userID)
	return e
}

// DeleteChallenges removes all pending challenges owned by an account.
func (r *sqlRepository) DeleteChallenges(userID string) error {
	_, e := r.exec("DELETE FROM auth_challenges WHERE user_id="+r.dialect.Placeholder(1), userID)
	return e
}
