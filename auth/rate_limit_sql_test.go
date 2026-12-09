package auth

import (
	"context"
	"strings"
	"testing"
	"time"

	rl "github.com/go-hypercube/go-hypercube/ratelimiter"
	sqllimit "github.com/go-hypercube/hypercube-ratelimiter-sql"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestSQLRateLimiterSingleConnection prevents admissions from nesting inside auth transactions.
func TestSQLRateLimiterSingleConnection(t *testing.T) {
	f := newFixture(t, nil)
	f.db.SetMaxOpenConns(1)
	exerciseAuthSQLRateLimits(t, f.store)
}

// exerciseAuthSQLRateLimits verifies independent SQL instances share auth budgets and connections.
func exerciseAuthSQLRateLimits(t *testing.T, store *SQLStore) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	options := DefaultOptions()
	options.Phone = true
	options.MFA = MFAOptional
	options.Hasher = fastHasher{}
	options.Keys = map[string][]byte{"test": []byte(strings.Repeat("k", 32))}
	options.ActiveKey = "test"
	options.Sender = SenderFunc(func(context.Context, Message) error { return nil })
	prefix := uuid.NewString() + "/"
	var instances []*sqllimit.Limiter
	scopes := make(map[string]bool)
	options.NewRateLimiter = func(namespace string, policy rl.Policy) (rl.Limiter, error) {
		limiter, err := sqllimit.New(store.DB, sqllimit.Dialect(store.Dialect), policy, prefix+namespace)
		if err != nil {
			return nil, err
		}
		instances = append(instances, limiter)
		scopes[policy.Scope(prefix+namespace)] = true
		return limiter, nil
	}
	first, err := NewService(options, store)
	require.NoError(t, err)
	second, err := NewService(options, store)
	require.NoError(t, err)
	require.Len(t, instances, 8)
	require.NoError(t, instances[0].Migrate(ctx))
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for scope := range scopes {
			for _, table := range []string{"hypercube_ratelimiter_events", "hypercube_ratelimiter_state"} {
				_, err := store.DB.ExecContext(cleanup, "DELETE FROM "+table+" WHERE scope="+store.Dialect.Placeholder(1), scope)
				require.NoError(t, err)
			}
		}
	})
	value := uuid.NewString() + "@example.com"
	token, err := first.BeginRegistration(ctx, Email, value, "one")
	require.NoError(t, err)
	message := <-first.delivery
	_, err = second.BeginPasswordReset(ctx, Email, value, "two")
	require.ErrorIs(t, err, ErrRateLimited, "separate SQL limiter instances must share send budgets")
	result, err := first.CompleteRegistration(ctx, token, message.Code, testPassword, LoginOptions{Guard: BearerGuard})
	require.NoError(t, err)
	_, err = second.Login(ctx, Email, value, testPassword, LoginOptions{Guard: SessionGuard, IP: "three"})
	require.NoError(t, err)
	_, err = first.ConfirmPassword(ctx, *result.Principal, testPassword, "")
	require.NoError(t, err)
	_, err = first.BeginIdentifierChange(ctx, *result.Principal, Phone, "+14155550999", "")
	require.NoError(t, err)
	_, err = first.BeginMFAEnrollment(ctx, result.Principal, "")
	require.NoError(t, err)
	_, err = second.ConfirmMFAEnrollment(ctx, result.Principal, "", "wrong")
	require.ErrorIs(t, err, ErrInvalidChallenge)
	for _, limiter := range instances {
		_, err = limiter.DeleteExpired(ctx)
		require.NoError(t, err)
	}
}
