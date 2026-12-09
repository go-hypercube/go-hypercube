package auth

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	_ "github.com/mattn/go-sqlite3"
	"github.com/pquerna/otp/totp"
)

const testPassword = "a sufficiently long password"

type fastHasher struct{}

func (fastHasher) Hash(_ context.Context, p string) (string, error)    { return digest(p), nil }
func (fastHasher) Verify(_ context.Context, p, h string) (bool, error) { return digest(p) == h, nil }
func (fastHasher) NeedsRehash(string) bool                             { return false }

type testClock struct{ micros atomic.Int64 }

func (c *testClock) Now() time.Time          { return time.UnixMicro(c.micros.Load()).UTC() }
func (c *testClock) Advance(d time.Duration) { c.micros.Add(d.Microseconds()) }

type fixture struct {
	s        *Service
	db       *sql.DB
	store    *SQLStore
	clock    *testClock
	messages chan Message
	ctx      context.Context
}

func newFixture(t *testing.T, configure func(*Options)) *fixture {
	t.Helper()
	db, e := sql.Open("sqlite3", filepath.Join(t.TempDir(), "auth.db")+"?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=5000&_txlock=immediate")
	must(t, e)
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { _ = db.Close() })
	store, e := NewSQLStore(db, database.SQLite)
	must(t, e)
	migrations, e := Migrations(database.SQLite)
	must(t, e)
	for _, m := range migrations {
		for _, q := range m.Up {
			_, e = db.Exec(q)
			must(t, e)
		}
	}
	clock := &testClock{}
	clock.micros.Store(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).UnixMicro())
	messages := make(chan Message, 128)
	o := DefaultOptions()
	o.Phone = true
	o.Clock = clock.Now
	o.NewRateLimiter = memoryRateLimiterFactory(func() time.Time { return o.Clock() })
	o.Hasher = fastHasher{}
	o.Keys = map[string][]byte{"one": []byte(strings.Repeat("k", 32))}
	o.ActiveKey = "one"
	o.Sender = SenderFunc(func(ctx context.Context, m Message) error {
		select {
		case messages <- m:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if configure != nil {
		configure(&o)
	}
	s, e := NewService(o, store)
	must(t, e)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.RunDelivery(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return &fixture{s, db, store, clock, messages, ctx}
}

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func checkError(t *testing.T, e, want error) {
	t.Helper()
	if !errors.Is(e, want) {
		t.Fatalf("got %v, want %v", e, want)
	}
}

func (f *fixture) message(t *testing.T) Message {
	t.Helper()
	select {
	case m := <-f.messages:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("delivery did not run")
		return Message{}
	}
}

func (f *fixture) register(t *testing.T, value string, guard Guard) Result {
	t.Helper()
	token, e := f.s.BeginRegistration(f.ctx, Email, value, "127.0.0.1")
	must(t, e)
	m := f.message(t)
	result, e := f.s.CompleteRegistration(f.ctx, token, m.Code, testPassword, LoginOptions{Guard: guard, IP: "127.0.0.1"})
	must(t, e)
	return result
}

func TestRegistrationPasswordsAndIdentifierLifecycle(t *testing.T) {
	f := newFixture(t, nil)
	ctx := f.ctx
	token, e := f.s.BeginRegistration(ctx, Email, "First@Example.com", "ip")
	must(t, e)
	m := f.message(t)
	if m.To != "first@example.com" {
		t.Fatalf("not normalized: %q", m.To)
	}
	var count int
	must(t, f.db.QueryRow("SELECT COUNT(*) FROM auth_users").Scan(&count))
	if count != 0 {
		t.Fatal("unverified user created")
	}
	_, e = f.s.CompleteRegistration(ctx, token, "wrong", testPassword, LoginOptions{Guard: SessionGuard})
	checkError(t, e, ErrInvalidChallenge)
	result, e := f.s.CompleteRegistration(ctx, token, m.Code, testPassword, LoginOptions{Guard: SessionGuard})
	must(t, e)
	_, e = f.s.CompleteRegistration(ctx, token, m.Code, testPassword, LoginOptions{Guard: SessionGuard})
	checkError(t, e, ErrInvalidChallenge)
	p := *result.Principal
	must(t, f.s.RequireVerified(ctx, p, Email))
	_, e = f.s.Login(ctx, Email, "first@example.com", "wrong", LoginOptions{Guard: BearerGuard, IP: "ip"})
	checkError(t, e, ErrInvalidCredentials)
	change, e := f.s.BeginIdentifierChange(ctx, p, Phone, "+14155550123", "")
	must(t, e)
	phone := f.message(t)
	must(t, f.s.CompleteIdentifierChange(ctx, p, change, phone.Code))
	_, e = f.s.AuthenticateSession(ctx, p.SessionID)
	checkError(t, e, ErrUnauthenticated)
	login, e := f.s.Login(ctx, Phone, "+14155550123", testPassword, LoginOptions{Guard: BearerGuard, IP: "ip"})
	must(t, e)
	if login.Principal.UserID != p.UserID {
		t.Fatal("phone created a different account")
	}
	ids, e := f.s.Identifiers(ctx, p.UserID)
	must(t, e)
	if len(ids) != 2 {
		t.Fatalf("identifiers: %v", ids)
	}
	tokenRecord := Token{}
	must(t, f.store.Transact(ctx, func(r Repository) error {
		var e error
		tokenRecord, e = r.GetToken(digest(login.Tokens.AccessToken))
		return e
	}))
	if tokenRecord.ID == login.Tokens.AccessToken {
		t.Fatal("cleartext token stored")
	}
}

func TestChallengeAttemptLimitExpiryAndConcurrency(t *testing.T) {
	f := newFixture(t, nil)
	token, e := f.s.BeginRegistration(f.ctx, Email, "attempt@example.com", "ip")
	must(t, e)
	m := f.message(t)
	for i := 0; i < 5; i++ {
		_, e = f.s.CompleteRegistration(f.ctx, token, "bad", testPassword, LoginOptions{Guard: SessionGuard})
		checkError(t, e, ErrInvalidChallenge)
	}
	_, e = f.s.CompleteRegistration(f.ctx, token, m.Code, testPassword, LoginOptions{Guard: SessionGuard})
	checkError(t, e, ErrInvalidChallenge)
	token, e = f.s.BeginRegistration(f.ctx, Email, "expires@example.com", "ip")
	must(t, e)
	m = f.message(t)
	f.clock.Advance(11 * time.Minute)
	_, e = f.s.CompleteRegistration(f.ctx, token, m.Code, testPassword, LoginOptions{Guard: SessionGuard})
	checkError(t, e, ErrInvalidChallenge)
	token, e = f.s.BeginRegistration(f.ctx, Email, "race@example.com", "ip")
	must(t, e)
	m = f.message(t)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var successes atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := f.s.CompleteRegistration(f.ctx, token, m.Code, testPassword, LoginOptions{Guard: BearerGuard})
			if err == nil {
				successes.Add(1)
			} else if !errors.Is(err, ErrInvalidChallenge) {
				t.Errorf("race error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("successes: %d", successes.Load())
	}
}

func TestRefreshRotationReplayAndAbsoluteExpiry(t *testing.T) {
	f := newFixture(t, nil)
	initial := f.register(t, "refresh@example.com", BearerGuard)
	next, e := f.s.Refresh(f.ctx, initial.Tokens.RefreshToken)
	must(t, e)
	_, e = f.s.AuthenticateToken(f.ctx, next.AccessToken)
	must(t, e)
	_, e = f.s.Refresh(f.ctx, initial.Tokens.RefreshToken)
	checkError(t, e, ErrUnauthenticated)
	_, e = f.s.AuthenticateToken(f.ctx, next.AccessToken)
	checkError(t, e, ErrUnauthenticated)
	_, e = f.s.Refresh(f.ctx, next.RefreshToken)
	checkError(t, e, ErrUnauthenticated)
	fresh, e := f.s.Login(f.ctx, Email, "refresh@example.com", testPassword, LoginOptions{Guard: BearerGuard})
	must(t, e)
	f.clock.Advance(16 * time.Minute)
	_, e = f.s.AuthenticateToken(f.ctx, fresh.Tokens.AccessToken)
	checkError(t, e, ErrUnauthenticated)
	rotated, e := f.s.Refresh(f.ctx, fresh.Tokens.RefreshToken)
	must(t, e)
	f.clock.Advance(30 * 24 * time.Hour)
	_, e = f.s.Refresh(f.ctx, rotated.RefreshToken)
	checkError(t, e, ErrUnauthenticated)
	must(t, f.s.Cleanup(f.ctx))
}

func TestConcurrentRefreshRevokesFamily(t *testing.T) {
	f := newFixture(t, nil)
	initial := f.register(t, "race-refresh@example.com", BearerGuard)
	start := make(chan struct{})
	results := make(chan TokenPair, 2)
	failures := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			p, e := f.s.Refresh(f.ctx, initial.Tokens.RefreshToken)
			if e != nil {
				failures <- e
			} else {
				results <- p
			}
		}()
	}
	close(start)
	wg.Wait()
	if len(results) != 1 || len(failures) != 1 {
		t.Fatalf("successes=%d failures=%d", len(results), len(failures))
	}
	checkError(t, <-failures, ErrUnauthenticated)
	p := <-results
	_, e := f.s.AuthenticateToken(f.ctx, p.AccessToken)
	checkError(t, e, ErrUnauthenticated)
}

func TestPasswordResetRevokesGrantsAndPendingMFA(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.MFA = MFAOptional })
	initial := f.register(t, "reset@example.com", SessionGuard)
	p := *initial.Principal
	enroll, e := f.s.BeginMFAEnrollment(f.ctx, &p, "")
	must(t, e)
	code, e := totp.GenerateCode(enroll.Secret, f.clock.Now())
	must(t, e)
	confirmed, e := f.s.ConfirmMFAEnrollment(f.ctx, &p, "", code)
	must(t, e)
	if len(confirmed.RecoveryCodes) != 10 {
		t.Fatal("missing recovery codes")
	}
	pending, e := f.s.Login(f.ctx, Email, "reset@example.com", testPassword, LoginOptions{Guard: BearerGuard, IP: "ip"})
	must(t, e)
	if pending.Next != "mfa" || pending.Principal != nil || pending.Tokens != nil {
		t.Fatalf("MFA bypass: %+v", pending)
	}
	f.clock.Advance(time.Minute)
	reset, e := f.s.BeginPasswordReset(f.ctx, Email, "reset@example.com", "ip")
	must(t, e)
	m := f.message(t)
	must(t, f.s.ResetPassword(f.ctx, reset, m.Code, "a different sufficiently long password"))
	_, e = f.s.CompleteMFA(f.ctx, pending.Challenge, confirmed.RecoveryCodes[0], true)
	checkError(t, e, ErrInvalidChallenge)
	next, e := f.s.Login(f.ctx, Email, "reset@example.com", "a different sufficiently long password", LoginOptions{Guard: BearerGuard, IP: "ip"})
	must(t, e)
	if next.Next != "mfa" {
		t.Fatal("password reset removed MFA")
	}
	complete, e := f.s.CompleteMFA(f.ctx, next.Challenge, confirmed.RecoveryCodes[0], true)
	must(t, e)
	_, e = f.s.AuthenticateToken(f.ctx, complete.Tokens.AccessToken)
	must(t, e)
	another, e := f.s.Login(f.ctx, Email, "reset@example.com", "a different sufficiently long password", LoginOptions{Guard: BearerGuard, IP: "ip"})
	must(t, e)
	_, e = f.s.CompleteMFA(f.ctx, another.Challenge, confirmed.RecoveryCodes[0], true)
	checkError(t, e, ErrInvalidChallenge)
}

func TestRequiredMFAEnrollmentAndReplay(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.MFA = MFARequired })
	pending := f.register(t, "required@example.com", BearerGuard)
	if pending.Next != "enroll_mfa" || pending.Tokens != nil || pending.Principal != nil {
		t.Fatal("required enrollment bypass")
	}
	enroll, e := f.s.BeginMFAEnrollment(f.ctx, nil, pending.Challenge)
	must(t, e)
	code, e := totp.GenerateCode(enroll.Secret, f.clock.Now())
	must(t, e)
	complete, e := f.s.ConfirmMFAEnrollment(f.ctx, nil, pending.Challenge, code)
	must(t, e)
	if complete.Tokens == nil || complete.Principal.MFAVerifiedAt == nil {
		t.Fatal("missing MFA completion")
	}
	checkError(t, f.s.DisableMFA(f.ctx, *complete.Principal), ErrForbidden)
	login, e := f.s.Login(f.ctx, Email, "required@example.com", testPassword, LoginOptions{Guard: BearerGuard, IP: "ip"})
	must(t, e)
	_, e = f.s.CompleteMFA(f.ctx, login.Challenge, code, false)
	checkError(t, e, ErrInvalidChallenge)
	f.clock.Advance(30 * time.Second)
	code, e = totp.GenerateCode(enroll.Secret, f.clock.Now())
	must(t, e)
	_, e = f.s.CompleteMFA(f.ctx, login.Challenge, code, false)
	must(t, e)
}

func TestDisableUserAndStaleSession(t *testing.T) {
	f := newFixture(t, nil)
	initial := f.register(t, "disabled@example.com", SessionGuard)
	must(t, f.s.DisableUser(f.ctx, initial.Principal.UserID))
	_, e := f.s.AuthenticateSession(f.ctx, initial.Principal.SessionID)
	checkError(t, e, ErrUnauthenticated)
	_, e = f.s.Login(f.ctx, Email, "disabled@example.com", testPassword, LoginOptions{Guard: BearerGuard})
	checkError(t, e, ErrInvalidCredentials)
}

func TestRateLimitsAreSharedAcrossServiceInstances(t *testing.T) {
	f := newFixture(t, nil)
	second, e := NewService(f.s.options, f.store)
	must(t, e)
	for i := 0; i < 5; i++ {
		_, e = f.s.Login(f.ctx, Email, "missing@example.com", "password", LoginOptions{Guard: BearerGuard, IP: "ip"})
		checkError(t, e, ErrInvalidCredentials)
	}
	_, e = second.Login(f.ctx, Email, "missing@example.com", "password", LoginOptions{Guard: BearerGuard, IP: "different-ip"})
	checkError(t, e, ErrRateLimited)
	f.clock.Advance(time.Minute)
	_, e = second.Login(f.ctx, Email, "missing@example.com", "password", LoginOptions{Guard: BearerGuard, IP: "ip"})
	checkError(t, e, ErrInvalidCredentials)
}

func TestArgon2AndEncryption(t *testing.T) {
	ctx := context.Background()
	hasher := Argon2id{}
	hash, e := hasher.Hash(ctx, testPassword)
	must(t, e)
	if hasher.NeedsRehash(hash) {
		t.Fatal("unexpected rehash")
	}
	ok, e := hasher.Verify(ctx, testPassword, hash)
	must(t, e)
	if !ok {
		t.Fatal("password mismatch")
	}
	ok, e = hasher.Verify(ctx, "wrong", hash)
	must(t, e)
	if ok {
		t.Fatal("accepted wrong password")
	}
	_, e = hasher.Verify(ctx, testPassword, "$argon2id$v=19$m=999999999,t=99,p=255$salt$hash")
	checkError(t, e, ErrInvalidCredentials)
	f := newFixture(t, nil)
	encrypted, e := f.s.encrypt("secret", "purpose")
	must(t, e)
	if strings.Contains(encrypted, "secret") {
		t.Fatal("plaintext secret")
	}
	plain, e := f.s.decrypt(encrypted, "purpose")
	must(t, e)
	if plain != "secret" {
		t.Fatal("decrypt mismatch")
	}
	_, e = f.s.decrypt(encrypted, "other-purpose")
	checkError(t, e, ErrUnavailable)
}

type blockingHasher struct{ started, release chan struct{} }

func (h *blockingHasher) Hash(ctx context.Context, p string) (string, error) {
	return fastHasher{}.Hash(ctx, p)
}
func (h *blockingHasher) NeedsRehash(string) bool { return false }
func (h *blockingHasher) Verify(ctx context.Context, p, hash string) (bool, error) {
	close(h.started)
	select {
	case <-h.release:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	return fastHasher{}.Verify(ctx, p, hash)
}

func TestLoginRechecksIdentifierAfterPasswordVerification(t *testing.T) {
	hasher := &blockingHasher{make(chan struct{}), make(chan struct{})}
	f := newFixture(t, func(o *Options) { o.Hasher = hasher })
	initial := f.register(t, "old@example.com", SessionGuard)
	done := make(chan error, 1)
	go func() {
		_, e := f.s.Login(f.ctx, Email, "old@example.com", testPassword, LoginOptions{Guard: BearerGuard, IP: "ip"})
		done <- e
	}()
	<-hasher.started
	token, e := f.s.BeginIdentifierChange(f.ctx, *initial.Principal, Email, "new@example.com", identifierID(Email, "old@example.com"))
	must(t, e)
	m := f.message(t)
	must(t, f.s.CompleteIdentifierChange(f.ctx, *initial.Principal, token, m.Code))
	close(hasher.release)
	checkError(t, <-done, ErrInvalidCredentials)
}

func TestLoginPolicyAppliesToRegistration(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.AllowLogin = func(context.Context, User) error { return ErrForbidden } })
	token, e := f.s.BeginRegistration(f.ctx, Email, "policy@example.com", "ip")
	must(t, e)
	m := f.message(t)
	_, e = f.s.CompleteRegistration(f.ctx, token, m.Code, testPassword, LoginOptions{Guard: BearerGuard})
	checkError(t, e, ErrForbidden)
	var grants int
	must(t, f.db.QueryRow("SELECT COUNT(*) FROM auth_grants").Scan(&grants))
	if grants != 0 {
		t.Fatal("registration bypassed login policy")
	}
}

func TestLastEnabledLoginMethodIsPreserved(t *testing.T) {
	f := newFixture(t, nil)
	initial := f.register(t, "last@example.com", SessionGuard)
	must(t, f.store.Transact(f.ctx, func(r Repository) error {
		return r.SaveExternal(ExternalAccount{"disabled-provider", initial.Principal.UserID, "disabled", "https://example.com", "subject"})
	}))
	checkError(t, f.s.RemoveIdentifier(f.ctx, *initial.Principal, identifierID(Email, "last@example.com")), ErrLastMethod)
}

type (
	failingTokenStore      struct{ Store }
	failingTokenRepository struct{ Repository }
)

func (failingTokenRepository) SaveToken(Token) error { return errors.New("injected storage failure") }

func (s failingTokenStore) Transact(ctx context.Context, fn func(Repository) error) error {
	return s.Store.Transact(ctx, func(r Repository) error { return fn(failingTokenRepository{r}) })
}

func TestTokenStorageFailureRollsBackGrant(t *testing.T) {
	f := newFixture(t, nil)
	initial := f.register(t, "rollback@example.com", SessionGuard)
	broken, e := NewService(f.s.options, failingTokenStore{f.store})
	must(t, e)
	result, e := broken.Login(f.ctx, Email, "rollback@example.com", testPassword, LoginOptions{Guard: BearerGuard, IP: "ip"})
	if e == nil || result.Tokens != nil {
		t.Fatal("storage failure granted access")
	}
	sessions, e := f.s.Sessions(f.ctx, *initial.Principal)
	must(t, e)
	if len(sessions) != 1 {
		t.Fatalf("partial grant survived: %d", len(sessions))
	}
}

// TestIdentifierChangeAccountCooldown prevents rotating destinations from bypassing limits.
func TestIdentifierChangeAccountCooldown(t *testing.T) {
	f := newFixture(t, nil)
	a := f.register(t, "a@example.com", SessionGuard)
	b := f.register(t, "b@example.com", SessionGuard)
	_, e := f.s.BeginIdentifierChange(f.ctx, *a.Principal, Phone, "+14155550123", "")
	must(t, e)
	for _, value := range []string{"+14155550124", "+14155550125"} {
		_, e = f.s.BeginIdentifierChange(f.ctx, *a.Principal, Phone, value, "")
		checkError(t, e, ErrRateLimited)
	}
	_, e = f.s.BeginIdentifierChange(f.ctx, *b.Principal, Phone, "+14155550123", "")
	checkError(t, e, ErrRateLimited)
	f.clock.Advance(f.s.options.ResendCooldown)
	_, e = f.s.BeginIdentifierChange(f.ctx, *a.Principal, Phone, "+14155550124", "")
	must(t, e)
}

// TestEnrollmentChallengeOverridesSession protects account switching during enrollment.
func TestEnrollmentChallengeOverridesSession(t *testing.T) {
	f := newFixture(t, nil)
	a := f.register(t, "a@example.com", SessionGuard)
	f.s.options.MFA = MFARequired
	b := f.register(t, "b@example.com", BearerGuard)
	_, e := f.s.BeginMFAEnrollment(f.ctx, a.Principal, "invalid")
	checkError(t, e, ErrInvalidChallenge)
	enroll, e := f.s.BeginMFAEnrollment(f.ctx, a.Principal, b.Challenge)
	must(t, e)
	code, e := totp.GenerateCode(enroll.Secret, f.clock.Now())
	must(t, e)
	result, e := f.s.ConfirmMFAEnrollment(f.ctx, a.Principal, b.Challenge, code)
	must(t, e)
	if result.Principal == nil || result.Principal.UserID == a.Principal.UserID {
		t.Fatal("enrollment did not complete for challenge owner")
	}
	f.s.options.MFA = MFAOptional
	_, e = f.s.AuthenticateSession(f.ctx, a.Principal.SessionID)
	must(t, e)
	var count int
	must(t, f.db.QueryRow("SELECT COUNT(*) FROM auth_factors WHERE id=?", a.Principal.UserID).Scan(&count))
	if count != 0 {
		t.Fatal("created factor for cookie owner")
	}
}
