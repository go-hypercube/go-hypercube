package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	rl "github.com/go-hypercube/go-hypercube/ratelimiter"
	memorylimit "github.com/go-hypercube/hypercube-ratelimiter-memory"
	"github.com/stretchr/testify/require"
)

// memoryRateLimiterFactory shares each policy's real memory limiter across services.
func memoryRateLimiterFactory(now func() time.Time) func(string, rl.Policy) (rl.Limiter, error) {
	var mu sync.Mutex
	instances := make(map[string]rl.Limiter)
	return func(namespace string, policy rl.Policy) (rl.Limiter, error) {
		mu.Lock()
		defer mu.Unlock()
		scope := policy.Scope(namespace)
		if limiter := instances[scope]; limiter != nil {
			return limiter, nil
		}
		limiter, err := memorylimit.NewWithClock(policy, now)
		if err != nil {
			return nil, err
		}
		instances[scope] = limiter
		return limiter, nil
	}
}

// TestAuthFlowsUseRateLimiter rejects each protected operation before changing records.
func TestAuthFlowsUseRateLimiter(t *testing.T) {
	provider := newProtocolServer(t).provider()
	for _, flow := range []struct {
		name  string
		rules []string
		run   func(context.Context, *fixture, Principal) error
	}{
		{"login", []string{"auth/ip", "auth/identifier"}, func(ctx context.Context, f *fixture, _ Principal) error {
			_, err := f.s.Login(ctx, Email, "rate@example.com", testPassword, LoginOptions{Guard: BearerGuard, IP: "ip"})
			return err
		}},
		{"registration", []string{"auth/ip", "auth/identifier", "auth/resend"}, func(ctx context.Context, f *fixture, _ Principal) error {
			_, err := f.s.BeginRegistration(ctx, Email, "next@example.com", "ip")
			return err
		}},
		{"password reset", []string{"auth/ip", "auth/identifier", "auth/resend"}, func(ctx context.Context, f *fixture, _ Principal) error {
			_, err := f.s.BeginPasswordReset(ctx, Email, "rate@example.com", "ip")
			return err
		}},
		{"password confirmation", []string{"auth/ip", "auth/identifier"}, func(ctx context.Context, f *fixture, p Principal) error {
			_, err := f.s.ConfirmPassword(ctx, p, testPassword, "")
			return err
		}},
		{"identifier change", []string{"auth/resend"}, func(ctx context.Context, f *fixture, p Principal) error {
			_, err := f.s.BeginIdentifierChange(ctx, p, Phone, "+14155550123", "")
			return err
		}},
		{"MFA confirmation", []string{"auth/mfa-enroll"}, func(ctx context.Context, f *fixture, p Principal) error {
			_, err := f.s.ConfirmMFAEnrollment(ctx, &p, "", "wrong")
			return err
		}},
		{"OAuth", []string{"auth/ip", "auth/identifier"}, func(ctx context.Context, f *fixture, _ Principal) error {
			_, err := f.s.BeginOAuth(ctx, "oidc", OAuthOptions{Login: LoginOptions{Guard: SessionGuard, IP: "ip"}, BrowserBinding: strings.Repeat("b", 32)})
			return err
		}},
		{"native", []string{"auth/ip", "auth/identifier"}, func(ctx context.Context, f *fixture, _ Principal) error {
			_, err := f.s.BeginNative(ctx, "oidc", "native-client", "ip", nil)
			return err
		}},
	} {
		for _, namespace := range flow.rules {
			for _, failure := range []error{nil, errors.New("backend unavailable")} {
				t.Run(flow.name+"/"+namespace+"/"+map[bool]string{true: "denied", false: "error"}[failure == nil], func(t *testing.T) {
					blocked := false
					var calls int
					var verifies atomic.Int64
					f := newFixture(t, func(o *Options) {
						o.MFA = MFAOptional
						o.BaseURL = "https://app.example"
						o.Providers["oidc"] = provider
						o.Hasher = rateCountingHasher{PasswordHasher: fastHasher{}, verifies: &verifies}
						factory := o.NewRateLimiter
						o.NewRateLimiter = func(name string, policy rl.Policy) (rl.Limiter, error) {
							limiter, err := factory(name, policy)
							return rl.Func(func(ctx context.Context, key string, cost int64) (rl.Result, error) {
								if blocked && name == namespace {
									calls++
									return rl.Result{}, failure
								}
								return limiter.Allow(ctx, key, cost)
							}), err
						}
					})
					initial := f.register(t, "rate@example.com", SessionGuard)
					_, err := f.s.BeginMFAEnrollment(f.ctx, initial.Principal, "")
					require.NoError(t, err)
					var before int
					require.NoError(t, f.db.QueryRow("SELECT COUNT(*) FROM auth_challenges").Scan(&before))
					blocked = true
					err = flow.run(f.ctx, f, *initial.Principal)
					if failure == nil {
						require.ErrorIs(t, err, ErrRateLimited)
					} else {
						require.ErrorIs(t, err, failure)
					}
					require.Equal(t, 1, calls, "admission must not be retried")
					require.Zero(t, verifies.Load(), "denied operations must not verify passwords")
					var after int
					require.NoError(t, f.db.QueryRow("SELECT COUNT(*) FROM auth_challenges").Scan(&after))
					require.Equal(t, before, after, "denied operations must not create challenges")
				})
			}
		}
	}
}

// rateCountingHasher records expensive verification work while retaining real hash behavior.
type rateCountingHasher struct {
	// PasswordHasher supplies the inexpensive test hashing implementation.
	PasswordHasher
	// verifies counts password checks across requests.
	verifies *atomic.Int64
}

// Verify records an attempted password check before forwarding it.
func (h rateCountingHasher) Verify(ctx context.Context, password, hash string) (bool, error) {
	h.verifies.Add(1)
	return h.PasswordHasher.Verify(ctx, password, hash)
}

// TestRateLimitHTTPResponse preserves structured rejection responses through the plugin.
func TestRateLimitHTTPResponse(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.IdentifierAttempts = 1 })
	server, client, _ := authSite(t, f, nil)
	input := map[string]string{"value": "missing@example.com", "password": "wrong"}
	status, _, _ := httpJSON(t, client, http.MethodPost, server.URL+"/api/auth/login", input, "")
	require.Equal(t, http.StatusUnauthorized, status)
	status, body, _ := httpJSON(t, client, http.MethodPost, server.URL+"/api/auth/login", input, "")
	require.Equal(t, http.StatusTooManyRequests, status)
	require.Contains(t, string(body), `"code":"rate_limited"`)
}

// TestRateAdmissionContext bounds backend work and propagates cancellation before admission.
func TestRateAdmissionContext(t *testing.T) {
	for _, earlier := range []bool{false, true} {
		t.Run(map[bool]string{false: "bounded", true: "caller deadline"}[earlier], func(t *testing.T) {
			f := newFixture(t, nil)
			options := f.s.options
			failure := errors.New("backend failure")
			var calls int
			var admissionDeadline time.Time
			var admissionDone <-chan struct{}
			options.NewRateLimiter = func(_ string, _ rl.Policy) (rl.Limiter, error) {
				return rl.Func(func(ctx context.Context, _ string, cost int64) (rl.Result, error) {
					calls++
					require.EqualValues(t, 1, cost)
					deadline, ok := ctx.Deadline()
					require.True(t, ok)
					require.WithinDuration(t, time.Now().Add(5*time.Second), deadline, time.Second)
					admissionDeadline = deadline
					admissionDone = ctx.Done()
					return rl.Result{}, failure
				}), nil
			}
			service, err := NewService(options, f.store)
			require.NoError(t, err)
			ctx := t.Context()
			if earlier {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 4500*time.Millisecond)
				defer cancel()
			}
			_, err = service.Login(ctx, Email, "missing@example.com", "bad", LoginOptions{Guard: BearerGuard})
			require.ErrorIs(t, err, failure)
			require.Equal(t, 1, calls)
			if earlier {
				want, _ := ctx.Deadline()
				require.Equal(t, want, admissionDeadline)
			}
			select {
			case <-admissionDone:
			default:
				t.Fatal("admission context was not released")
			}
			canceled, cancel := context.WithCancel(t.Context())
			cancel()
			_, err = service.BeginRegistration(canceled, Email, "cancel@example.com", "ip")
			require.ErrorIs(t, err, context.Canceled)
			require.Equal(t, 1, calls, "a canceled request must not reach the limiter")
		})
	}
}

// TestLoginRateBudgets isolates IP and identity budgets and resets them at minute boundaries.
func TestLoginRateBudgets(t *testing.T) {
	for _, rule := range []string{"IP", "identifier"} {
		t.Run(rule, func(t *testing.T) {
			f := newFixture(t, func(o *Options) {
				o.IPAttempts, o.IdentifierAttempts = 2, 2
			})
			f.clock.Advance(59 * time.Second)
			login := func(i int, independent bool) error {
				value, ip := "missing@example.com", "same-ip"
				if rule == "IP" || independent {
					value = fmt.Sprintf("missing%d@example.com", i)
				}
				if rule == "identifier" || independent {
					ip = fmt.Sprintf("ip%d", i)
				}
				_, err := f.s.Login(f.ctx, Email, value, "bad", LoginOptions{Guard: BearerGuard, IP: ip})
				return err
			}
			require.ErrorIs(t, login(0, false), ErrInvalidCredentials)
			require.ErrorIs(t, login(1, false), ErrInvalidCredentials)
			require.ErrorIs(t, login(2, false), ErrRateLimited)
			require.ErrorIs(t, login(3, true), ErrInvalidCredentials)
			f.clock.Advance(time.Second - time.Microsecond)
			require.ErrorIs(t, login(4, false), ErrRateLimited)
			f.clock.Advance(time.Microsecond)
			require.ErrorIs(t, login(5, false), ErrInvalidCredentials)
		})
	}
}

// TestResendBudgetSharedAcrossFlowsAndServices prevents reset requests bypassing send cooldowns.
func TestResendBudgetSharedAcrossFlowsAndServices(t *testing.T) {
	f := newFixture(t, nil)
	_, err := f.s.BeginRegistration(f.ctx, Email, "send@example.com", "one")
	require.NoError(t, err)
	second, err := NewService(f.s.options, f.store)
	require.NoError(t, err)
	f.clock.Advance(time.Minute - time.Microsecond)
	_, err = second.BeginPasswordReset(f.ctx, Email, "send@example.com", "two")
	require.ErrorIs(t, err, ErrRateLimited)
	f.clock.Advance(time.Microsecond)
	_, err = second.BeginPasswordReset(f.ctx, Email, "send@example.com", "two")
	require.NoError(t, err)
}

// TestConcurrentRateAdmission shares an atomic identity budget across service instances.
func TestConcurrentRateAdmission(t *testing.T) {
	f := newFixture(t, nil)
	second, err := NewService(f.s.options, f.store)
	require.NoError(t, err)
	start := make(chan struct{})
	results := make(chan error, 20)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			service := []*Service{f.s, second}[i%2]
			_, err := service.Login(f.ctx, Email, "concurrent@example.com", "bad", LoginOptions{Guard: BearerGuard, IP: fmt.Sprintf("ip%d", i)})
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	var admitted, denied int
	for err := range results {
		switch {
		case errors.Is(err, ErrInvalidCredentials):
			admitted++
		case errors.Is(err, ErrRateLimited):
			denied++
		default:
			t.Fatalf("unexpected login result: %v", err)
		}
	}
	require.Equal(t, 5, admitted)
	require.Equal(t, 15, denied)
}

// replayingRateStore forces an auth callback replay after rolling back its first execution.
type replayingRateStore struct {
	// Store supplies the real transactional repository and cleanup implementation.
	Store
}

// Transact rolls back the first successful callback and then runs it again.
func (s replayingRateStore) Transact(ctx context.Context, fn func(Repository) error) error {
	discard := errors.New("discard first transaction")
	err := s.Store.Transact(ctx, func(r Repository) error {
		if err := fn(r); err != nil {
			return err
		}
		return discard
	})
	if !errors.Is(err, discard) {
		return err
	}
	return s.Store.Transact(ctx, fn)
}

// TestAuthTransactionReplayConsumesRateOnce prevents retries from spending a second budget unit.
func TestAuthTransactionReplayConsumesRateOnce(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.IdentifierAttempts = 1 })
	service, err := NewService(f.s.options, replayingRateStore{f.store})
	require.NoError(t, err)
	_, err = service.Login(f.ctx, Email, "replay@example.com", "wrong", LoginOptions{Guard: BearerGuard, IP: "one"})
	require.ErrorIs(t, err, ErrInvalidCredentials)
	_, err = service.Login(f.ctx, Email, "replay@example.com", "wrong", LoginOptions{Guard: BearerGuard, IP: "two"})
	require.ErrorIs(t, err, ErrRateLimited)
}

// TestAuthStorageFailureRetainsRateAdmission keeps quota spent after auth writes roll back.
func TestAuthStorageFailureRetainsRateAdmission(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.IdentifierAttempts = 2 })
	f.register(t, "storage@example.com", SessionGuard)
	broken, err := NewService(f.s.options, failingTokenStore{f.store})
	require.NoError(t, err)
	_, err = broken.Login(f.ctx, Email, "storage@example.com", testPassword, LoginOptions{Guard: BearerGuard, IP: "ip"})
	require.ErrorContains(t, err, "injected storage failure")
	_, err = f.s.Login(f.ctx, Email, "storage@example.com", testPassword, LoginOptions{Guard: BearerGuard, IP: "ip2"})
	require.ErrorIs(t, err, ErrRateLimited)
}

// TestRateAdmissionRevalidatesAuthorization prevents backend latency from retaining revoked access.
func TestRateAdmissionRevalidatesAuthorization(t *testing.T) {
	provider := newProtocolServer(t).provider()
	for _, flow := range []struct {
		name string
		run  func(*fixture, Principal) error
	}{
		{"password confirmation", func(f *fixture, p Principal) error {
			_, err := f.s.ConfirmPassword(f.ctx, p, testPassword, "")
			return err
		}},
		{"identifier change", func(f *fixture, p Principal) error {
			_, err := f.s.BeginIdentifierChange(f.ctx, p, Phone, "+14155550123", "")
			return err
		}},
		{"MFA enrollment", func(f *fixture, p Principal) error {
			_, err := f.s.ConfirmMFAEnrollment(f.ctx, &p, "", "wrong")
			return err
		}},
		{"OAuth linking", func(f *fixture, p Principal) error {
			_, err := f.s.BeginOAuth(f.ctx, "oidc", OAuthOptions{Login: LoginOptions{Guard: SessionGuard, IP: "ip"}, BrowserBinding: strings.Repeat("b", 32), LinkTo: &p})
			return err
		}},
		{"native linking", func(f *fixture, p Principal) error {
			_, err := f.s.BeginNative(f.ctx, "oidc", "native-client", "ip", &p)
			return err
		}},
	} {
		t.Run(flow.name, func(t *testing.T) {
			var revoke func(context.Context)
			f := newFixture(t, func(o *Options) {
				o.MFA = MFAOptional
				o.BaseURL = "https://app.example"
				o.Providers["oidc"] = provider
				factory := o.NewRateLimiter
				o.NewRateLimiter = func(namespace string, policy rl.Policy) (rl.Limiter, error) {
					limiter, err := factory(namespace, policy)
					return rl.Func(func(ctx context.Context, key string, cost int64) (rl.Result, error) {
						if revoke != nil {
							fn := revoke
							revoke = nil
							fn(ctx)
							// The authorization check must run even after admission succeeds.
							return rl.Result{Allowed: true}, nil
						}
						return limiter.Allow(ctx, key, cost)
					}), err
				}
			})
			initial := f.register(t, "revoked@example.com", SessionGuard)
			_, err := f.s.BeginMFAEnrollment(f.ctx, initial.Principal, "")
			require.NoError(t, err)
			revoke = func(ctx context.Context) { require.NoError(t, f.s.DisableUser(ctx, initial.Principal.UserID)) }
			err = flow.run(f, *initial.Principal)
			require.ErrorIs(t, err, ErrUnauthenticated)
		})
	}
}

// TestRateBackendErrorIsNotRetried keeps an uncertain admission outside SQL conflict retries.
func TestRateBackendErrorIsNotRetried(t *testing.T) {
	var calls int
	failure := errors.New("database is locked")
	f := newFixture(t, func(o *Options) {
		o.NewRateLimiter = func(string, rl.Policy) (rl.Limiter, error) {
			return rl.Func(func(context.Context, string, int64) (rl.Result, error) {
				calls++
				return rl.Result{Allowed: true}, failure
			}), nil
		}
	})
	_, err := f.s.Login(f.ctx, Email, "missing@example.com", "wrong", LoginOptions{Guard: BearerGuard})
	require.ErrorIs(t, err, failure)
	require.Equal(t, 1, calls)
}

// TestIPBudgetRetainedAfterIdentityRejection prevents partial admissions being refunded.
func TestIPBudgetRetainedAfterIdentityRejection(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.IPAttempts, o.IdentifierAttempts = 2, 1 })
	_, err := f.s.Login(f.ctx, Email, "one@example.com", "bad", LoginOptions{Guard: BearerGuard, IP: "one"})
	require.ErrorIs(t, err, ErrInvalidCredentials)
	_, err = f.s.Login(f.ctx, Email, "one@example.com", "bad", LoginOptions{Guard: BearerGuard, IP: "one"})
	require.ErrorIs(t, err, ErrRateLimited)
	_, err = f.s.Login(f.ctx, Email, "two@example.com", "bad", LoginOptions{Guard: BearerGuard, IP: "one"})
	require.ErrorIs(t, err, ErrRateLimited)
	_, err = f.s.Login(f.ctx, Email, "two@example.com", "bad", LoginOptions{Guard: BearerGuard, IP: "two"})
	require.ErrorIs(t, err, ErrInvalidCredentials)
}

// TestMFAEnrollmentRateSharedAcrossServices limits repeated enrollment proof attempts per account.
func TestMFAEnrollmentRateSharedAcrossServices(t *testing.T) {
	f := newFixture(t, func(o *Options) {
		o.MFA, o.ChallengeAttempts = MFAOptional, 2
	})
	initial := f.register(t, "enroll@example.com", SessionGuard)
	_, err := f.s.BeginMFAEnrollment(f.ctx, initial.Principal, "")
	require.NoError(t, err)
	second, err := NewService(f.s.options, f.store)
	require.NoError(t, err)
	for _, service := range []*Service{f.s, second} {
		_, err = service.ConfirmMFAEnrollment(f.ctx, initial.Principal, "", "wrong")
		require.ErrorIs(t, err, ErrInvalidChallenge)
	}
	_, err = second.ConfirmMFAEnrollment(f.ctx, initial.Principal, "", "wrong")
	require.ErrorIs(t, err, ErrRateLimited)
	f.clock.Advance(time.Minute)
	_, err = f.s.ConfirmMFAEnrollment(f.ctx, initial.Principal, "", "wrong")
	require.ErrorIs(t, err, ErrInvalidChallenge)
}

// TestPasswordConfirmationWithoutPasswordIsRateLimited bounds attempts on external-only accounts.
func TestPasswordConfirmationWithoutPasswordIsRateLimited(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.IdentifierAttempts = 2 })
	initial := f.register(t, "external@example.com", SessionGuard)
	require.NoError(t, f.store.Transact(f.ctx, func(r Repository) error {
		return r.SaveExternal(ExternalAccount{
			ID:     externalID("oidc", "https://issuer.example", "subject"),
			UserID: initial.Principal.UserID, Provider: "oidc", Issuer: "https://issuer.example", Subject: "subject",
		})
	}))
	_, err := f.db.Exec("DELETE FROM auth_passwords WHERE id=?", initial.Principal.UserID)
	require.NoError(t, err)
	for range 2 {
		_, err = f.s.ConfirmPassword(f.ctx, *initial.Principal, "wrong", "")
		require.ErrorIs(t, err, ErrNotFound)
	}
	_, err = f.s.ConfirmPassword(f.ctx, *initial.Principal, "wrong", "")
	require.ErrorIs(t, err, ErrRateLimited)
}

// TestRateLimiterConstruction ensures each rule receives its configured budget once.
func TestRateLimiterConstruction(t *testing.T) {
	f := newFixture(t, nil)
	options := f.s.options
	options.IPAttempts, options.IdentifierAttempts, options.ChallengeAttempts = 11, 3, 7
	options.ResendCooldown = 90 * time.Second
	policies := make(map[string]rl.Policy)
	factory := memoryRateLimiterFactory(f.clock.Now)
	options.NewRateLimiter = func(namespace string, policy rl.Policy) (rl.Limiter, error) {
		_, exists := policies[namespace]
		require.False(t, exists, "constructed a rule more than once")
		policies[namespace] = policy
		return factory(namespace, policy)
	}
	service, err := NewService(options, f.store)
	require.NoError(t, err)
	require.Equal(t, map[string]rl.Policy{
		"auth/ip":         {Algorithm: rl.FixedWindow, Limit: 11, Period: time.Minute},
		"auth/identifier": {Algorithm: rl.FixedWindow, Limit: 3, Period: time.Minute},
		"auth/mfa-enroll": {Algorithm: rl.FixedWindow, Limit: 7, Period: time.Minute},
		"auth/resend":     {Algorithm: rl.SlidingWindow, Limit: 1, Period: 90 * time.Second},
	}, policies)
	_, err = service.Login(t.Context(), Email, "missing@example.com", "bad", LoginOptions{Guard: BearerGuard})
	require.ErrorIs(t, err, ErrInvalidCredentials)
}

// TestRateLimiterConstructionFailures prevents missing or malformed admission backends.
func TestRateLimiterConstructionFailures(t *testing.T) {
	f := newFixture(t, nil)
	t.Run("missing factory", func(t *testing.T) {
		options := f.s.options
		options.NewRateLimiter = nil
		_, err := New(options)
		require.ErrorIs(t, err, ErrInvalidInput)
		_, err = NewService(options, f.store)
		require.ErrorIs(t, err, ErrInvalidInput)
	})
	for _, namespace := range []string{"auth/ip", "auth/identifier", "auth/mfa-enroll", "auth/resend"} {
		for _, typed := range []bool{false, true} {
			t.Run(namespace+"/"+map[bool]string{false: "nil", true: "typed nil"}[typed], func(t *testing.T) {
				options := f.s.options
				options.NewRateLimiter = func(name string, _ rl.Policy) (rl.Limiter, error) {
					if name == namespace {
						if typed {
							return (*memorylimit.Limiter)(nil), nil
						}
						return nil, nil
					}
					return rl.Func(func(context.Context, string, int64) (rl.Result, error) {
						return rl.Result{Allowed: true}, nil
					}), nil
				}
				_, err := NewService(options, f.store)
				require.ErrorIs(t, err, ErrInvalidInput)
				require.ErrorContains(t, err, namespace)
			})
		}
		t.Run(namespace+"/error", func(t *testing.T) {
			failure := errors.New("backend unavailable")
			options := f.s.options
			options.NewRateLimiter = func(name string, policy rl.Policy) (rl.Limiter, error) {
				if name == namespace {
					return nil, failure
				}
				return memorylimit.NewWithClock(policy, f.clock.Now)
			}
			_, err := NewService(options, f.store)
			require.ErrorIs(t, err, failure)
			require.ErrorContains(t, err, namespace)
		})
	}
	for _, configure := range []func(*Options){
		func(o *Options) { o.IPAttempts = 1_000_000_001 },
		func(o *Options) { o.IdentifierAttempts = 1_000_000_001 },
		func(o *Options) { o.ChallengeAttempts = 1_000_000_001 },
		func(o *Options) { o.ResendCooldown = 24*time.Hour + time.Microsecond },
		func(o *Options) { o.ResendCooldown = time.Nanosecond },
	} {
		options := f.s.options
		configure(&options)
		_, err := NewService(options, f.store)
		require.ErrorIs(t, err, rl.ErrInvalidPolicy)
	}
}
