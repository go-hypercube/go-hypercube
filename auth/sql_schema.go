package auth

import (
	"fmt"
	"strings"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/internal/sqltime"
	"github.com/go-hypercube/go-hypercube/migration"
)

// Migrations returns the native dialect schema, independent of feature flags.
func Migrations(d database.Dialect) ([]*migration.Migration, error) {
	if e := d.Validate(); e != nil {
		return nil, e
	}
	timestampType := sqltime.Type(d)
	uuidType, keyType, jsonType, boolType := "TEXT", "VARCHAR(64)", "TEXT CHECK (json_valid(payload))", "INTEGER CHECK (confirmed IN (0,1))"
	switch d {
	case database.Postgres:
		uuidType, jsonType, boolType = "UUID", "JSONB", "BOOLEAN"
	case database.MySQL:
		uuidType = "CHAR(36) CHARACTER SET ascii COLLATE ascii_bin"
		keyType = "VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin"
		jsonType, boolType = "JSON", "BOOLEAN"
	}
	up := []string{
		fmt.Sprintf("CREATE TABLE auth_users (id %s PRIMARY KEY, created_at %s NOT NULL, updated_at %s NOT NULL, disabled_at %s NULL)", uuidType, timestampType, timestampType, timestampType),
		fmt.Sprintf("CREATE TABLE auth_identifiers (id %s PRIMARY KEY, user_id %s NOT NULL, kind VARCHAR(16) NOT NULL, value VARCHAR(320) NOT NULL, verified_at %s NULL, FOREIGN KEY (user_id) REFERENCES auth_users(id))", keyType, uuidType, timestampType),
		"CREATE INDEX auth_identifiers_user_idx ON auth_identifiers (user_id)",
		fmt.Sprintf("CREATE TABLE auth_passwords (id %s PRIMARY KEY, hash TEXT NOT NULL, updated_at %s NOT NULL, FOREIGN KEY (id) REFERENCES auth_users(id))", uuidType, timestampType),
		fmt.Sprintf("CREATE TABLE auth_external_accounts (id %s PRIMARY KEY, user_id %s NOT NULL, provider VARCHAR(128) NOT NULL, issuer TEXT NOT NULL, subject TEXT NOT NULL, FOREIGN KEY (user_id) REFERENCES auth_users(id))", keyType, uuidType),
		"CREATE INDEX auth_external_accounts_user_idx ON auth_external_accounts (user_id)",
		fmt.Sprintf("CREATE TABLE auth_factors (id %s PRIMARY KEY, secret TEXT NOT NULL, confirmed %s NOT NULL, last_step BIGINT NOT NULL, FOREIGN KEY (id) REFERENCES auth_users(id))", uuidType, boolType),
		fmt.Sprintf("CREATE TABLE auth_recovery_codes (id %s PRIMARY KEY, user_id %s NOT NULL, FOREIGN KEY (user_id) REFERENCES auth_users(id))", keyType, uuidType),
		"CREATE INDEX auth_recovery_codes_user_idx ON auth_recovery_codes (user_id)",
		fmt.Sprintf("CREATE TABLE auth_grants (id %s PRIMARY KEY, user_id %s NOT NULL, kind VARCHAR(16) NOT NULL, method VARCHAR(128) NOT NULL, created_at %s NOT NULL, authenticated_at %s NOT NULL, mfa_at %s NULL, expires_at %s NOT NULL, revoked_at %s NULL, FOREIGN KEY (user_id) REFERENCES auth_users(id))", keyType, uuidType, timestampType, timestampType, timestampType, timestampType, timestampType),
		"CREATE INDEX auth_grants_user_idx ON auth_grants (user_id)",
		"CREATE INDEX auth_grants_expiry_idx ON auth_grants (expires_at)",
		fmt.Sprintf("CREATE TABLE auth_tokens (id %s PRIMARY KEY, grant_id %s NOT NULL, kind VARCHAR(16) NOT NULL, expires_at %s NOT NULL, used_at %s NULL, FOREIGN KEY (grant_id) REFERENCES auth_grants(id))", keyType, keyType, timestampType, timestampType),
		"CREATE INDEX auth_tokens_expiry_idx ON auth_tokens (expires_at)",
		fmt.Sprintf("CREATE TABLE auth_challenges (id %s PRIMARY KEY, purpose VARCHAR(32) NOT NULL, user_id %s NULL, secret_hash VARCHAR(128) NOT NULL, payload %s NOT NULL, expires_at %s NOT NULL, attempts INTEGER NOT NULL)", keyType, uuidType, jsonType, timestampType),
		"CREATE INDEX auth_challenges_user_idx ON auth_challenges (user_id)",
		"CREATE INDEX auth_challenges_expiry_idx ON auth_challenges (expires_at)",
		fmt.Sprintf("CREATE TABLE auth_rates (id %s PRIMARY KEY, attempt_count INTEGER NOT NULL, expires_at %s NOT NULL)", keyType, timestampType),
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
