package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/internal/sqltime"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestSQLRepositorySQLite runs the repository contract against the SQLite schema.
func TestSQLRepositorySQLite(t *testing.T) {
	f := newFixture(t, nil)
	exerciseSQLRepository(t, f.store)
}

// exerciseSQLRepository checks native types and every repository record on each backend.
func exerciseSQLRepository(t *testing.T, store *SQLStore) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	instant := time.Date(2030, 1, 2, 3, 4, 5, 123456789, time.FixedZone("offset", 3*3600))
	normalized := sqltime.Normalize(instant)
	userID := uuid.NewString()
	must(t, store.Transact(ctx, func(r Repository) error {
		user := User{ID: userID, CreatedAt: instant, UpdatedAt: instant}
		require.NoError(t, r.SaveUser(user))
		loaded, err := r.GetUser(userID)
		require.NoError(t, err)
		require.Equal(t, normalized, loaded.CreatedAt)
		require.Equal(t, normalized, loaded.UpdatedAt)
		require.Nil(t, loaded.DisabledAt)
		user.DisabledAt = &instant
		require.NoError(t, r.SaveUser(user))
		loaded, err = r.GetUser(userID)
		require.NoError(t, err)
		require.Equal(t, &normalized, loaded.DisabledAt)
		user.DisabledAt = nil
		require.NoError(t, r.SaveUser(user))
		loaded, err = r.GetUser(userID)
		require.NoError(t, err)
		require.Nil(t, loaded.DisabledAt)

		identifier := Identifier{ID: digest(userID), UserID: userID, Kind: Email, Value: "sql@example.com"}
		require.NoError(t, r.SaveIdentifier(identifier))
		id, err := r.GetIdentifier(identifier.ID)
		require.NoError(t, err)
		require.Nil(t, id.VerifiedAt)
		identifier.VerifiedAt = &instant
		require.NoError(t, r.SaveIdentifier(identifier))
		ids, err := r.Identifiers(userID)
		require.NoError(t, err)
		require.Len(t, ids, 1)
		require.Equal(t, &normalized, ids[0].VerifiedAt)
		identifier.VerifiedAt = nil
		require.NoError(t, r.SaveIdentifier(identifier))
		id, err = r.GetIdentifier(identifier.ID)
		require.NoError(t, err)
		require.Nil(t, id.VerifiedAt)

		require.NoError(t, r.SavePassword(Password{userID, "first", instant}))
		require.NoError(t, r.SavePassword(Password{userID, "updated", instant}))
		password, err := r.GetPassword(userID)
		require.NoError(t, err)
		require.Equal(t, Password{userID, "updated", normalized}, password)

		external := ExternalAccount{digest("external:" + userID), userID, "provider", "https://issuer.example", "first"}
		require.NoError(t, r.SaveExternal(external))
		external.Subject = "updated"
		require.NoError(t, r.SaveExternal(external))
		binding, err := r.GetExternal(external.ID)
		require.NoError(t, err)
		require.Equal(t, external, binding)
		bindings, err := r.Externals(userID)
		require.NoError(t, err)
		require.Equal(t, []ExternalAccount{external}, bindings)

		factor := Factor{ID: userID, Secret: "encrypted", LastStep: -1}
		require.NoError(t, r.SaveFactor(factor))
		storedFactor, err := r.GetFactor(userID)
		require.NoError(t, err)
		require.Equal(t, factor, storedFactor)
		factor.Confirmed = true
		factor.LastStep = 42
		require.NoError(t, r.SaveFactor(factor))
		storedFactor, err = r.GetFactor(userID)
		require.NoError(t, err)
		require.Equal(t, factor, storedFactor)
		recovery := RecoveryCode{digest("recovery:" + userID), userID}
		require.NoError(t, r.SaveRecovery(recovery))
		storedRecovery, err := r.GetRecovery(recovery.ID)
		require.NoError(t, err)
		require.Equal(t, recovery, storedRecovery)
		require.NoError(t, r.DeleteRecovery(recovery.ID))
		require.NoError(t, r.DeleteRecovery(recovery.ID))
		require.NoError(t, r.SaveRecovery(recovery))
		require.NoError(t, r.DeleteRecoveries(userID))
		_, err = r.GetRecovery(recovery.ID)
		require.ErrorIs(t, err, ErrNotFound)

		grant := Grant{ID: "Grant:" + userID, UserID: userID, Kind: BearerGuard, Method: "password", CreatedAt: instant, AuthenticatedAt: instant, ExpiresAt: instant.Add(time.Hour)}
		require.NoError(t, r.SaveGrant(grant))
		loadedGrant, err := r.GetGrant(grant.ID)
		require.NoError(t, err)
		require.Equal(t, normalized, loadedGrant.CreatedAt)
		require.Equal(t, normalized, loadedGrant.AuthenticatedAt)
		require.Equal(t, normalized.Add(time.Hour), loadedGrant.ExpiresAt)
		require.Nil(t, loadedGrant.MFAAt)
		require.Nil(t, loadedGrant.RevokedAt)
		grant.MFAAt, grant.RevokedAt = &instant, &instant
		require.NoError(t, r.SaveGrant(grant))
		grants, err := r.Grants(userID)
		require.NoError(t, err)
		require.Len(t, grants, 1)
		require.Equal(t, &normalized, grants[0].MFAAt)
		require.Equal(t, &normalized, grants[0].RevokedAt)
		grant.MFAAt, grant.RevokedAt = nil, nil
		require.NoError(t, r.SaveGrant(grant))
		loadedGrant, err = r.GetGrant(grant.ID)
		require.NoError(t, err)
		require.Nil(t, loadedGrant.MFAAt)
		require.Nil(t, loadedGrant.RevokedAt)
		otherGrant := grant
		otherGrant.ID = strings.ToLower(grant.ID)
		require.NoError(t, r.SaveGrant(otherGrant))
		grants, err = r.Grants(userID)
		require.NoError(t, err)
		require.Len(t, grants, 2, "opaque keys remain case-sensitive")

		token := Token{ID: digest("token:" + userID), GrantID: grant.ID, Kind: "refresh", ExpiresAt: instant.Add(time.Hour)}
		require.NoError(t, r.SaveToken(token))
		loadedToken, err := r.GetToken(token.ID)
		require.NoError(t, err)
		require.Equal(t, normalized.Add(time.Hour), loadedToken.ExpiresAt)
		require.Nil(t, loadedToken.UsedAt)
		token.UsedAt = &instant
		require.NoError(t, r.SaveToken(token))
		loadedToken, err = r.GetToken(token.ID)
		require.NoError(t, err)
		require.Equal(t, &normalized, loadedToken.UsedAt)
		token.UsedAt = nil
		require.NoError(t, r.SaveToken(token))
		loadedToken, err = r.GetToken(token.ID)
		require.NoError(t, err)
		require.Nil(t, loadedToken.UsedAt)

		challenge := Challenge{ID: digest("challenge:" + userID), Purpose: "register", Payload: `{"z":"مرحبا","a":{"value":true}}`, ExpiresAt: instant}
		require.NoError(t, r.SaveChallenge(challenge))
		loadedChallenge, err := r.GetChallenge(challenge.ID)
		require.NoError(t, err)
		require.Empty(t, loadedChallenge.UserID)
		require.JSONEq(t, challenge.Payload, loadedChallenge.Payload)
		require.Equal(t, normalized, loadedChallenge.ExpiresAt)
		challenge.UserID = userID
		challenge.Attempts = 2
		require.NoError(t, r.SaveChallenge(challenge))
		loadedChallenge, err = r.GetChallenge(challenge.ID)
		require.NoError(t, err)
		require.Equal(t, userID, loadedChallenge.UserID)
		require.Equal(t, 2, loadedChallenge.Attempts)
		require.NoError(t, r.DeleteChallenges(userID))
		_, err = r.GetChallenge(challenge.ID)
		require.ErrorIs(t, err, ErrNotFound)
		challenge.UserID = ""
		require.NoError(t, r.SaveChallenge(challenge))
		require.NoError(t, r.DeleteChallenge(challenge.ID))
		require.NoError(t, r.DeleteChallenge(challenge.ID))

		bucket := RateBucket{ID: digest("rate:" + userID), Count: 1, ExpiresAt: instant}
		require.NoError(t, r.SaveRate(bucket))
		bucket.Count = 2
		require.NoError(t, r.SaveRate(bucket))
		loadedBucket, err := r.GetRate(bucket.ID)
		require.NoError(t, err)
		require.Equal(t, RateBucket{bucket.ID, 2, normalized}, loadedBucket)
		require.NoError(t, r.DeleteIdentifier(identifier.ID))
		require.NoError(t, r.DeleteIdentifier(identifier.ID))
		_, err = r.GetIdentifier(identifier.ID)
		require.ErrorIs(t, err, ErrNotFound)
		require.NoError(t, r.DeleteExternal(external.ID))
		require.NoError(t, r.DeleteExternal(external.ID))
		_, err = r.GetExternal(external.ID)
		require.ErrorIs(t, err, ErrNotFound)
		require.NoError(t, r.DeleteFactor(userID))
		require.NoError(t, r.DeleteFactor(userID))
		_, err = r.GetFactor(userID)
		require.ErrorIs(t, err, ErrNotFound)
		return nil
	}))

	// A backend must reject invalid JSON rather than persist unusable flow state.
	err := store.Transact(ctx, func(r Repository) error {
		return r.SaveChallenge(Challenge{ID: digest("invalid:" + userID), Purpose: "test", Payload: "invalid", ExpiresAt: instant})
	})
	require.Error(t, err)
	rollback := errors.New("rollback test")
	err = store.Transact(ctx, func(r Repository) error {
		if err := r.SaveRate(RateBucket{ID: "rollback:" + userID, ExpiresAt: instant}); err != nil {
			return err
		}
		return rollback
	})
	require.ErrorIs(t, err, rollback)
	must(t, store.Transact(ctx, func(r Repository) error {
		_, err := r.GetRate("rollback:" + userID)
		require.ErrorIs(t, err, ErrNotFound)
		return nil
	}))
	exerciseSQLCleanup(t, store, userID, normalized)
	assertAuthNativeTypes(t, store)
}

// exerciseSQLCleanup verifies indexed expiry comparisons at microsecond boundaries.
func exerciseSQLCleanup(t *testing.T, store *SQLStore, userID string, now time.Time) {
	t.Helper()
	ctx := t.Context()
	ids := []string{"before:" + userID, "equal:" + userID, "after:" + userID}
	must(t, store.Transact(ctx, func(r Repository) error {
		for i, id := range ids {
			deadline := now.Add(time.Duration(i-1) * time.Microsecond)
			require.NoError(t, r.SaveGrant(Grant{ID: id, UserID: userID, Kind: BearerGuard, Method: "test", CreatedAt: now, AuthenticatedAt: now, ExpiresAt: deadline}))
			require.NoError(t, r.SaveToken(Token{ID: id, GrantID: id, Kind: "refresh", ExpiresAt: deadline, UsedAt: &now}))
			require.NoError(t, r.SaveChallenge(Challenge{ID: id, Purpose: "test", Payload: `{}`, ExpiresAt: deadline}))
			require.NoError(t, r.SaveRate(RateBucket{ID: id, ExpiresAt: deadline}))
		}
		return nil
	}))
	require.NoError(t, store.Cleanup(ctx, now))
	must(t, store.Transact(ctx, func(r Repository) error {
		for i, id := range ids {
			_, grantErr := r.GetGrant(id)
			_, tokenErr := r.GetToken(id)
			_, challengeErr := r.GetChallenge(id)
			_, rateErr := r.GetRate(id)
			for _, err := range []error{grantErr, tokenErr, challengeErr, rateErr} {
				if i < 2 {
					require.ErrorIs(t, err, ErrNotFound)
				} else {
					require.NoError(t, err)
				}
			}
		}
		return nil
	}))
}

// assertAuthNativeTypes inspects real database column metadata rather than schema strings.
func assertAuthNativeTypes(t *testing.T, store *SQLStore) {
	t.Helper()
	for _, tc := range []struct{ table, column, postgres, mysql, sqlite string }{
		{"auth_users", "id", "uuid", "char", "TEXT"},
		{"auth_users", "created_at", "timestamptz", "datetime", "TEXT"},
		{"auth_grants", "mfa_at", "timestamptz", "datetime", "TEXT"},
		{"auth_challenges", "user_id", "uuid", "char", "TEXT"},
		{"auth_challenges", "payload", "jsonb", "json", "TEXT"},
		{"auth_factors", "confirmed", "bool", "tinyint", "INTEGER"},
	} {
		var actual string
		switch store.Dialect {
		case database.Postgres:
			must(t, store.DB.QueryRowContext(t.Context(), "SELECT udt_name FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=$1 AND column_name=$2", tc.table, tc.column).Scan(&actual))
			require.Equal(t, tc.postgres, actual)
		case database.MySQL:
			must(t, store.DB.QueryRowContext(t.Context(), "SELECT data_type FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name=? AND column_name=?", tc.table, tc.column).Scan(&actual))
			require.Equal(t, tc.mysql, actual)
		case database.SQLite:
			must(t, store.DB.QueryRowContext(t.Context(), "SELECT type FROM pragma_table_info(?) WHERE name=?", tc.table, tc.column).Scan(&actual))
			require.Equal(t, tc.sqlite, actual)
		}
	}
}
