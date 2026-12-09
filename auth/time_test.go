package auth

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/internal/sqltime"
	"github.com/stretchr/testify/require"
)

// TestAuthDatetimeBoundaries preserves inclusive expiry and reauthentication cutoffs.
func TestAuthDatetimeBoundaries(t *testing.T) {
	for _, flow := range []string{"access", "grant", "challenge", "recent", "rate"} {
		for _, offset := range []time.Duration{-time.Microsecond, 0, time.Microsecond} {
			t.Run(flow+"/"+offset.String(), func(t *testing.T) {
				f := newFixture(t, func(o *Options) { o.ResendCooldown = time.Second })
				var deadline time.Time
				var check func() error
				var expired error
				switch flow {
				case "access":
					result := f.register(t, "access-boundary@example.com", BearerGuard)
					must(t, f.store.Transact(f.ctx, func(r Repository) error {
						token, err := r.GetToken(digest(result.Tokens.AccessToken))
						deadline = token.ExpiresAt
						return err
					}))
					check = func() error { _, err := f.s.AuthenticateToken(f.ctx, result.Tokens.AccessToken); return err }
					expired = ErrUnauthenticated
				case "grant":
					result := f.register(t, "grant-boundary@example.com", SessionGuard)
					deadline = *result.ExpiresAt
					check = func() error { _, err := f.s.AuthenticateSession(f.ctx, result.Principal.SessionID); return err }
					expired = ErrUnauthenticated
				case "challenge":
					token, err := f.s.BeginRegistration(f.ctx, Email, "challenge-boundary@example.com", "ip")
					require.NoError(t, err)
					must(t, f.store.Transact(f.ctx, func(r Repository) error {
						challenge, err := r.GetChallenge(digest(token))
						deadline = challenge.ExpiresAt
						return err
					}))
					check = func() error {
						return f.store.Transact(f.ctx, func(r Repository) error { _, err := f.s.readChallenge(r, token, "register"); return err })
					}
					expired = ErrInvalidChallenge
				case "recent":
					result := f.register(t, "recent-boundary@example.com", SessionGuard)
					deadline = result.Principal.AuthenticatedAt.Add(f.s.options.RecentLifetime)
					check = func() error { return f.s.CheckRecent(f.ctx, *result.Principal) }
					expired = ErrForbidden
				case "rate":
					deadline = f.clock.Now().Add(time.Second)
					_, err := f.s.BeginRegistration(f.ctx, Email, "boundary@example.com", "ip")
					require.NoError(t, err)
					check = func() error {
						_, err := f.s.BeginRegistration(f.ctx, Email, "boundary@example.com", "ip")
						return err
					}
					// A window is available again at its deadline, unlike an expiring credential.
					f.clock.micros.Store(deadline.Add(offset).UnixMicro())
					if offset < 0 {
						require.ErrorIs(t, check(), ErrRateLimited)
					} else {
						require.NoError(t, check())
					}
					return
				}
				f.clock.micros.Store(deadline.Add(offset).UnixMicro())
				if offset < 0 {
					require.NoError(t, check())
				} else {
					require.ErrorIs(t, check(), expired)
				}
			})
		}
	}
}

// TestAuthDatetimeJSON checks native Go timestamps, nullable fields, and response precision.
func TestAuthDatetimeJSON(t *testing.T) {
	instant := time.Date(2030, 1, 2, 3, 4, 5, 123456789, time.FixedZone("offset", 3*3600))
	f := newFixture(t, func(o *Options) {
		o.Clock = func() time.Time { return instant }
		o.SessionLifetime = time.Hour + 789*time.Nanosecond
	})
	result := f.register(t, "precision@example.com", SessionGuard)
	normalized := sqltime.Normalize(instant)
	require.Equal(t, normalized.Add(time.Hour), *result.ExpiresAt)
	require.Equal(t, normalized, result.Principal.AuthenticatedAt)
	require.Nil(t, result.Principal.MFAVerifiedAt)
	var grant Grant
	must(t, f.store.Transact(f.ctx, func(r Repository) error {
		var err error
		grant, err = r.GetGrant(result.Principal.SessionID)
		return err
	}))
	require.Equal(t, *result.ExpiresAt, grant.ExpiresAt)
	encoded, err := json.Marshal(grant)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(encoded, &fields))
	require.Equal(t, "2030-01-02T00:04:05.123456Z", fields["created_at"])
	require.Equal(t, "2030-01-02T01:04:05.123456Z", fields["expires_at"])
	require.NotContains(t, fields, "mfa_at")
	require.NotContains(t, fields, "revoked_at")
	grant.MFAAt, grant.RevokedAt = sqltime.Pointer(instant), sqltime.Pointer(instant)
	encoded, err = json.Marshal(grant)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(encoded, &fields))
	require.Equal(t, "2030-01-02T00:04:05.123456Z", fields["mfa_at"])
	require.Equal(t, "2030-01-02T00:04:05.123456Z", fields["revoked_at"])
	encoded, err = json.Marshal(Result{Next: "linked"})
	require.NoError(t, err)
	require.JSONEq(t, `{"next":"linked"}`, string(encoded))
	encoded, err = json.Marshal(Identifier{ID: "id", Kind: Email, Value: "test@example.com"})
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"id","kind":"email","value":"test@example.com","verified_at":null}`, string(encoded))
}
