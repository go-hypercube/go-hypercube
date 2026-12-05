package auth

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/session"
	"github.com/stretchr/testify/require"
)

// emptyAccessTokens simulates a misconfigured credential generator.
type emptyAccessTokens struct {
	// RandomTokens supplies normal credential validation.
	session.RandomTokens
}

// Generate deliberately returns an unusable credential without an error.
func (emptyAccessTokens) Generate(context.Context, time.Time) (string, error) { return "", nil }

// TestInvalidGeneratedAccessTokenRollsBackGrant rejects invalid generator output
// as an internal failure so the transaction cannot leave an orphaned grant.
func TestInvalidGeneratedAccessTokenRollsBackGrant(t *testing.T) {
	f := newFixture(t, nil)
	initial := f.register(t, "bad-token@example.com", SessionGuard)
	options := f.s.options
	options.AccessTokens = emptyAccessTokens{}
	broken, err := NewService(options, f.store)
	require.NoError(t, err)
	result, err := broken.Login(f.ctx, Email, "bad-token@example.com", testPassword, LoginOptions{Guard: BearerGuard, IP: "ip"})
	require.ErrorIs(t, err, session.ErrInvalidToken)
	require.Nil(t, result.Tokens)
	grants, err := f.s.Sessions(f.ctx, *initial.Principal)
	require.NoError(t, err)
	require.Len(t, grants, 1)
}

// TestSessionDataSurvivesRefreshAndHonorsRevocation exercises first-party auth
// and shared session data through HTTP with both access-token formats.
func TestSessionDataSurvivesRefreshAndHonorsRevocation(t *testing.T) {
	for _, kind := range []string{"opaque", "jwt"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t, func(o *Options) {
				if kind == "jwt" {
					tokens, err := session.NewJWTTokens([]byte(strings.Repeat("s", 32)), "auth-test", "api")
					require.NoError(t, err)
					o.AccessTokens = tokens
				}
			})
			server, client, _ := authSite(t, f, nil)
			login := f.register(t, "session@example.com", BearerGuard)
			status, body, response := httpJSON(t, client, "GET", server.URL+"/test/session-data?value=kept", nil, login.Tokens.AccessToken)
			require.Equal(t, 200, status, string(body))
			require.JSONEq(t, `{"value":"kept"}`, string(body))
			require.Empty(t, response.Cookies())
			pair, err := f.s.Refresh(f.ctx, login.Tokens.RefreshToken)
			require.NoError(t, err)
			status, body, _ = httpJSON(t, client, "GET", server.URL+"/test/session-data", nil, pair.AccessToken)
			require.Equal(t, 200, status, string(body))
			require.JSONEq(t, `{"value":"kept"}`, string(body))
			require.NoError(t, f.s.LogoutEverywhere(f.ctx, *login.Principal))
			status, _, _ = httpJSON(t, client, "GET", server.URL+"/test/session-data", nil, pair.AccessToken)
			require.Equal(t, 401, status)
		})
	}
}
