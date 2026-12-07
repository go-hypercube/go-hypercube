// Package auth provides configurable authentication for Hypercube applications.
package auth

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrNotFound means the requested auth record is absent.
	ErrNotFound = errors.New("auth: not found")
	// ErrInvalidCredentials means primary credentials could not be verified.
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	// ErrInvalidChallenge means challenge proof is invalid, consumed, or expired.
	ErrInvalidChallenge = errors.New("auth: invalid or expired challenge")
	// ErrUnauthenticated means no active grant authorizes the request.
	ErrUnauthenticated = errors.New("auth: authentication required")
	// ErrForbidden means policy denies the authenticated operation.
	ErrForbidden = errors.New("auth: operation not permitted")
	// ErrConflict means the requested identifier or binding already exists.
	ErrConflict = errors.New("auth: already exists")
	// ErrRateLimited means a configured attempt limit was exceeded.
	ErrRateLimited = errors.New("auth: too many attempts")
	// ErrInvalidInput means configuration or request inputs are invalid.
	ErrInvalidInput = errors.New("auth: invalid input")
	// ErrDisabled means the requested authentication feature is disabled.
	ErrDisabled = errors.New("auth: feature disabled")
	// ErrLastMethod prevents removing the last enabled login method.
	ErrLastMethod = errors.New("auth: cannot remove the last login method")
	// ErrUnavailable means a required authentication service is unavailable.
	ErrUnavailable = errors.New("auth: service unavailable")
)

// IdentifierKind selects a supported login identifier channel.
type IdentifierKind string

const (
	Email IdentifierKind = "email"
	Phone IdentifierKind = "phone"
)

// Guard selects browser sessions or API bearer credentials.
type Guard string

const (
	SessionGuard Guard = "session"
	BearerGuard  Guard = "bearer"
)

// MFAMode selects the default second-factor policy.
type MFAMode string

const (
	MFADisabled MFAMode = "disabled"
	MFAOptional MFAMode = "optional"
	MFARequired MFAMode = "required"
)

// User is the authentication account independent of application profile data.
type User struct {
	// ID is the stable internal account identifier.
	ID string `json:"id"`
	// CreatedAt records account creation time.
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt records the latest account update.
	UpdatedAt time.Time `json:"updated_at"`
	// DisabledAt denies authentication when non-nil.
	DisabledAt *time.Time `json:"disabled_at,omitempty"`
}

// Identifier binds a normalized login address to an account.
type Identifier struct {
	// ID is the derived identifier lookup key.
	ID string `json:"id"`
	// UserID identifies the owning account.
	UserID string `json:"-"`
	// Kind selects email or phone verification.
	Kind IdentifierKind `json:"kind"`
	// Value is the normalized email address or E.164 phone number.
	Value string `json:"value"`
	// VerifiedAt records verification time, or is nil while unverified.
	VerifiedAt *time.Time `json:"verified_at"`
}

// Password stores an account's password hash.
type Password struct {
	// ID identifies the account; Hash contains the encoded password hash.
	ID, Hash string
	// UpdatedAt records password change time.
	UpdatedAt time.Time
}

// ExternalAccount binds a verified provider identity to an account.
type ExternalAccount struct {
	// ID is the binding key; UserID owns the binding; Provider selects the adapter; Issuer and Subject identify the external account.
	ID, UserID, Provider, Issuer, Subject string
}

// Factor stores an account's encrypted TOTP enrollment and replay state.
type Factor struct {
	// ID identifies the account; Secret contains encrypted TOTP key material.
	ID, Secret string
	// Confirmed indicates that enrollment proof succeeded.
	Confirmed bool
	// LastStep records the last consumed TOTP step to prevent replay.
	LastStep int64
}

// RecoveryCode stores ownership of a hashed single-use recovery code.
type RecoveryCode struct {
	// ID is the recovery-code digest; UserID identifies its owner.
	ID, UserID string
}

// Grant is an authentication session, separate from the web session cache.
type Grant struct {
	// ID is the stable authentication session identifier.
	ID string `json:"id"`
	// UserID identifies the authenticated account.
	UserID string `json:"-"`
	// Kind restricts the grant to its credential transport.
	Kind Guard `json:"kind"`
	// Method records how primary authentication succeeded.
	Method string `json:"method"`
	// CreatedAt records creation time.
	CreatedAt time.Time `json:"created_at"`
	// AuthenticatedAt records the last primary authentication time.
	AuthenticatedAt time.Time `json:"authenticated_at"`
	// MFAAt records second-factor verification, or is nil when absent.
	MFAAt *time.Time `json:"mfa_at,omitempty"`
	// ExpiresAt is the absolute grant deadline.
	ExpiresAt time.Time `json:"expires_at"`
	// RevokedAt records revocation time, or is nil while active.
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// Token stores the digest and replay state of an API credential.
type Token struct {
	// ID is the credential digest; GrantID identifies its grant; Kind selects access or refresh.
	ID, GrantID, Kind string
	// ExpiresAt records the credential deadline.
	ExpiresAt time.Time
	// UsedAt records consumption, or is nil while unused.
	UsedAt *time.Time
}

// Challenge.Payload contains flow state, never a cleartext password or TOTP secret.
type Challenge struct {
	// ID identifies flow state; Purpose selects the flow; UserID identifies its owner; SecretHash verifies proof; Payload contains serialized state.
	ID, Purpose, UserID, SecretHash, Payload string
	// ExpiresAt is the challenge deadline.
	ExpiresAt time.Time
	// Attempts counts failed proof attempts.
	Attempts int
}

// RateBucket counts shared authentication attempts in a bounded window.
type RateBucket struct {
	// ID is the derived rate-limit key.
	ID string
	// Count records attempts within the window.
	Count int
	// ExpiresAt ends the window.
	ExpiresAt time.Time
}

// Principal describes an authenticated account and its authoritative grant.
type Principal struct {
	// UserID identifies the authenticated account.
	UserID string `json:"user_id"`
	// SessionID identifies the authoritative authentication grant.
	SessionID string `json:"session_id"`
	// Method records the primary authentication method.
	Method string `json:"method"`
	// AuthenticatedAt records the last primary authentication time.
	AuthenticatedAt time.Time `json:"authenticated_at"`
	// MFAVerifiedAt records second-factor verification, or is nil if absent.
	MFAVerifiedAt *time.Time `json:"mfa_verified_at,omitempty"`
}

// TokenPair returns API credentials after login or refresh.
type TokenPair struct {
	// AccessToken authenticates API requests until expiry or grant revocation.
	AccessToken string `json:"access_token"`
	// RefreshToken is the opaque single-use credential for obtaining a replacement pair.
	RefreshToken string `json:"refresh_token"`
	// TokenType is Bearer.
	TokenType string `json:"token_type"`
	// ExpiresIn is the access credential lifetime in seconds.
	ExpiresIn int64 `json:"expires_in"`
}

// Result represents completed authentication or the next required challenge.
type Result struct {
	// Principal is populated after authentication completes.
	Principal *Principal `json:"principal,omitempty"`
	// Tokens contains credentials for a completed bearer login.
	Tokens *TokenPair `json:"tokens,omitempty"`
	// Challenge identifies pending verification state.
	Challenge string `json:"challenge,omitempty"`
	// Next names the next action required by the client.
	Next string `json:"next,omitempty"`
	// ExpiresAt bounds the grant or challenge, or is nil when no deadline applies.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// LoginOptions is supplied by the application/transport, not copied blindly from JSON.
type LoginOptions struct {
	// Guard selects the intended credential transport.
	Guard Guard
	// Remember requests the longer browser grant lifetime.
	Remember bool
	// IP supplies the trusted source address for rate limiting.
	IP string
}

// Enrollment returns initial TOTP setup material.
type Enrollment struct {
	// Secret is the cleartext setup key shown to its owner.
	Secret string `json:"secret"`
	// URL is the authenticator provisioning URI.
	URL string `json:"url"`
}

// Event reports an authentication lifecycle event without credentials.
type Event struct {
	// Name identifies the event; UserID and SessionID identify its subject; Method identifies the authentication method.
	Name, UserID, SessionID, Method string
	// Time records the event using the authentication clock.
	Time time.Time
}

// UserDirectory exposes account lookup to other application components.
type UserDirectory interface {
	// User retrieves an account by its internal ID.
	User(context.Context, string) (User, error)
}

// PasswordHasher abstracts password hashing and hash upgrades.
type PasswordHasher interface {
	// Hash returns an encoded salted hash for a password.
	Hash(context.Context, string) (string, error)
	// Verify checks a password against an encoded hash.
	Verify(context.Context, string, string) (bool, error)
	// NeedsRehash reports whether the stored hash needs upgrading.
	NeedsRehash(string) bool
}

// Message contains a verification or recovery delivery request.
type Message struct {
	// Locale captures the originating catalog language for delayed delivery.
	Locale string
	// Kind selects the delivery channel.
	Kind IdentifierKind
	// To is the destination; Purpose describes the flow; Code contains confidential proof.
	To, Purpose, Code string
}

// Sender delivers authentication messages with cancellation and deadlines.
type Sender interface {
	// Send delivers a message without retaining its confidential code.
	Send(context.Context, Message) error
}

// SenderFunc adapts a function to Sender.
type SenderFunc func(context.Context, Message) error

// Send calls the wrapped sender function.
func (f SenderFunc) Send(ctx context.Context, m Message) error { return f(ctx, m) }

// Repository is scoped to one serializable transaction. Implementations must
// enforce unique IDs and identifier/external ownership. Do not retain it.
type Repository interface {
	// GetUser loads the account by its record ID.
	GetUser(string) (User, error)
	// SaveUser persists the account within the transaction.
	SaveUser(User) error
	// GetIdentifier loads the login identifier by its record ID.
	GetIdentifier(string) (Identifier, error)
	// SaveIdentifier persists the login identifier within the transaction.
	SaveIdentifier(Identifier) error
	// Identifiers lists identifiers owned by an account.
	Identifiers(string) ([]Identifier, error)
	// DeleteIdentifier removes the login identifier by its record ID.
	DeleteIdentifier(string) error
	// GetPassword loads the password hash by its record ID.
	GetPassword(string) (Password, error)
	// SavePassword persists the password hash within the transaction.
	SavePassword(Password) error
	// GetExternal loads the external provider binding by its record ID.
	GetExternal(string) (ExternalAccount, error)
	// SaveExternal persists the external provider binding within the transaction.
	SaveExternal(ExternalAccount) error
	// Externals lists external bindings owned by an account.
	Externals(string) ([]ExternalAccount, error)
	// DeleteExternal removes the external provider binding by its record ID.
	DeleteExternal(string) error
	// GetFactor loads the TOTP factor by its record ID.
	GetFactor(string) (Factor, error)
	// SaveFactor persists the TOTP factor within the transaction.
	SaveFactor(Factor) error
	// DeleteFactor removes the TOTP factor by its record ID.
	DeleteFactor(string) error
	// GetRecovery loads the recovery-code digest by its record ID.
	GetRecovery(string) (RecoveryCode, error)
	// SaveRecovery persists the recovery-code digest within the transaction.
	SaveRecovery(RecoveryCode) error
	// DeleteRecovery removes the recovery-code digest by its record ID.
	DeleteRecovery(string) error
	// DeleteRecoveries removes all recovery codes owned by an account.
	DeleteRecoveries(string) error
	// GetGrant loads the authentication grant by its record ID.
	GetGrant(string) (Grant, error)
	// SaveGrant persists the authentication grant within the transaction.
	SaveGrant(Grant) error
	// Grants lists grants owned by an account.
	Grants(string) ([]Grant, error)
	// GetToken loads the token digest by its record ID.
	GetToken(string) (Token, error)
	// SaveToken persists the token digest within the transaction.
	SaveToken(Token) error
	// GetChallenge loads the authentication challenge by its record ID.
	GetChallenge(string) (Challenge, error)
	// SaveChallenge persists the authentication challenge within the transaction.
	SaveChallenge(Challenge) error
	// DeleteChallenge removes the authentication challenge by its record ID.
	DeleteChallenge(string) error
	// DeleteChallenges removes all pending challenges owned by an account.
	DeleteChallenges(string) error
	// GetRate loads the rate bucket by its record ID.
	GetRate(string) (RateBucket, error)
	// SaveRate persists the rate bucket within the transaction.
	SaveRate(RateBucket) error
}

// Store executes serializable transactions. It may retry callbacks: callbacks
// must contain database work only, never delivery or external side effects.
type Store interface {
	// Transact executes the callback in a serializable transaction, optionally retrying conflicts.
	Transact(context.Context, func(Repository) error) error
	// Cleanup removes records that no longer need retention at the supplied time.
	Cleanup(context.Context, time.Time) error
}

// principalKey isolates authenticated request metadata in context.
type principalKey struct{}

// Current returns the principal attached by auth middleware.
func Current(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
