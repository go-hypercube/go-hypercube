// Package session stores string data independently of HTTP and authentication.
package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
)

var (
	// ErrProviderRequired means session functionality requires a supplied provider.
	ErrProviderRequired = errors.New("session provider required")
	// ErrNotFound means the session does not exist or has expired.
	ErrNotFound = errors.New("session not found or expired")
	// ErrInvalidToken means a credential failed validation.
	ErrInvalidToken = errors.New("invalid session token")
	// ErrInvalidOptions means provider configuration is invalid.
	ErrInvalidOptions = errors.New("invalid session options")
	// ErrInvalidated prevents a destroyed handle from recreating its session.
	ErrInvalidated = errors.New("session invalidated")
)

// Record is a detached storage value. Stores must not retain mutable maps.
type Record struct {
	// ExpiresAt is the absolute deadline, checked independently of backend TTLs.
	ExpiresAt time.Time `json:"expires_at"`
	// Values contains application string data.
	Values map[string]string `json:"values"`
	// Flash contains data consumed on the next load.
	Flash map[string]string `json:"flash,omitempty"`
}

// Store persists records using provider-generated, namespaced digest keys.
// Concurrent saves use last-write-wins semantics.
type Store interface {
	// Load returns ErrNotFound for absent records.
	Load(context.Context, string) (Record, error)
	// Save replaces the record, including its expiry.
	Save(context.Context, string, Record) error
	// Delete removes the record; missing records are successful deletions.
	Delete(context.Context, string) error
}

// Options configures a provider. Injected stores remain caller-owned.
type Options struct {
	// Store is required and must support concurrent requests.
	Store Store
	// Tokens defaults to cryptographically random opaque credentials.
	Tokens TokenStrategy
	// Lifetime defaults to two hours.
	Lifetime time.Duration
	// Timeout bounds each storage operation and defaults to five seconds.
	Timeout time.Duration
	// Namespace isolates applications sharing storage.
	Namespace string
}

// Provider owns configuration without starting background work.
type Provider struct {
	// options is immutable after construction.
	options Options
}

// New validates options and fills omitted defaults.
func New(o Options) (*Provider, error) {
	if reflectutil.IsNil(o.Store) {
		return nil, fmt.Errorf("%w: store required", ErrInvalidOptions)
	}
	if o.Tokens != nil && reflectutil.IsNil(o.Tokens) {
		return nil, fmt.Errorf("%w: nil token strategy", ErrInvalidOptions)
	}
	if validator, ok := o.Store.(interface{ Validate() error }); ok {
		if err := validator.Validate(); err != nil {
			return nil, err
		}
	}
	if o.Tokens == nil {
		o.Tokens = RandomTokens{}
	}
	if o.Lifetime == 0 {
		o.Lifetime = 2 * time.Hour
	}
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Second
	}
	if o.Namespace == "" {
		o.Namespace = "hypercube:session:"
	}
	if o.Lifetime < 0 || o.Timeout < 0 {
		return nil, ErrInvalidOptions
	}
	if len(o.Namespace) > 160 {
		return nil, fmt.Errorf("%w: namespace exceeds 160 bytes", ErrInvalidOptions)
	}
	for _, b := range []byte(o.Namespace) {
		if b < 33 || b > 126 {
			return nil, fmt.Errorf("%w: namespace must be printable ASCII without spaces", ErrInvalidOptions)
		}
	}
	return &Provider{options: o}, nil
}

// Validate checks that the provider was constructed with usable dependencies.
// A nil provider requires explicit configuration; a zero-value provider is invalid.
func (p *Provider) Validate() error {
	if p == nil {
		return ErrProviderRequired
	}
	if reflectutil.IsNil(p.options.Store) || reflectutil.IsNil(p.options.Tokens) || p.options.Lifetime <= 0 || p.options.Timeout <= 0 || p.options.Namespace == "" {
		return ErrInvalidOptions
	}
	if v, ok := p.options.Store.(interface{ Validate() error }); ok {
		return v.Validate()
	}
	return nil
}

// Create returns an unsaved session. Save returns its first usable token.
func (p *Provider) Create(ctx context.Context) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return p.fresh("", "", time.Now().Add(p.options.Lifetime)), nil
}

// key hashes credentials and separates trusted IDs from bearer tokens.
func (p *Provider) key(kind, value string) string {
	sum := sha256.Sum256([]byte(value))
	return p.options.Namespace + kind + ":" + hex.EncodeToString(sum[:])
}

// fresh constructs isolated mutable state.
func (p *Provider) fresh(key, token string, expiry time.Time) *Session {
	return &Session{provider: p, key: key, token: token, record: Record{ExpiresAt: expiry, Values: map[string]string{}, Flash: map[string]string{}}}
}

// Load validates a bearer token and retrieves its persisted data.
func (p *Provider) Load(ctx context.Context, token string) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if token == "" || len(token) > 4096 {
		return nil, ErrInvalidToken
	}
	if err := p.options.Tokens.Validate(ctx, token); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	return p.load(ctx, p.key("token", token), token)
}

// OpenID loads data for an already-authorized stable identifier, or starts it
// empty. This is a trusted server API: never pass an unverified client ID.
// The caller must check authentication and revocation before every call.
func (p *Provider) OpenID(ctx context.Context, id string, expiry time.Time) (*Session, error) {
	if id == "" || !expiry.After(time.Now()) {
		return nil, ErrNotFound
	}
	key := p.key("id", id)
	s, err := p.load(ctx, key, "")
	if errors.Is(err, ErrNotFound) {
		s, err = p.fresh(key, "", expiry), nil
	}
	if err == nil {
		s.bound = true
		s.record.ExpiresAt = minTime(s.record.ExpiresAt, expiry)
	}
	return s, err
}

// load enforces expiry even when a backend retains expired bytes.
func (p *Provider) load(ctx context.Context, key, token string) (*Session, error) {
	ctx, cancel := context.WithTimeout(ctx, p.options.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r, err := p.options.Store.Load(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("load session: %w", err)
	}
	if !r.ExpiresAt.After(time.Now()) {
		return nil, ErrNotFound
	}
	s := p.fresh(key, token, r.ExpiresAt)
	s.record.Values = maps.Clone(r.Values)
	if s.record.Values == nil {
		s.record.Values = map[string]string{}
	}
	s.flashed = maps.Clone(r.Flash)
	s.dirty = len(r.Flash) > 0
	return s, nil
}

// minTime returns the earlier deadline.
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// Session is a mutable request handle. Its methods serialize access; separate
// requests do not lock each other. Save before writing response headers.
type Session struct {
	// mu serializes handle state and persistence.
	mu sync.Mutex
	// provider owns storage and credential configuration.
	provider *Provider
	// key is the persisted lookup key; token is returned only to its holder.
	key, token string
	// record holds data awaiting persistence.
	record Record
	// flashed holds values consumed by this request.
	flashed map[string]string
	// dirty indicates pending persistence; destroyed disallows further saves.
	dirty, destroyed bool
	// credentialChanged requests cookie delivery after explicit saves.
	credentialChanged bool
	// rotate causes the next save to replace the bearer credential.
	rotate bool
	// bound marks data addressed by a trusted stable ID rather than a token.
	bound bool
}

// Get returns a value and whether the key exists.
func (s *Session) Get(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.record.Values[key]
	return v, ok
}

// Put replaces a string value.
func (s *Session) Put(key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record.Values[key] = value
	s.dirty = true
}

// Delete removes a value.
func (s *Session) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.record.Values, key)
	s.dirty = true
}

// Flash stores a string for the next load.
func (s *Session) Flash(key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record.Flash[key] = value
	s.dirty = true
}

// Flashed returns a string consumed on this load, or empty when absent.
func (s *Session) Flashed(key string) string { s.mu.Lock(); defer s.mu.Unlock(); return s.flashed[key] }

// Deadline returns the absolute expiry.
func (s *Session) Deadline() time.Time { s.mu.Lock(); defer s.mu.Unlock(); return s.record.ExpiresAt }

// Changed reports whether HTTP integration needs to save or clear a cookie.
func (s *Session) Changed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dirty || s.destroyed || s.credentialChanged
}

// Destroyed reports successful invalidation.
func (s *Session) Destroyed() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.destroyed }

// SetDeadline sets expiry and requests a replacement token on the next save.
func (s *Session) SetDeadline(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record.ExpiresAt = t
	s.dirty = true
	s.rotate = !s.bound
}

// Save persists pending data and returns the token, or empty for trusted-ID data.
func (s *Session) Save(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.save(ctx)
}

// Renew persists a new credential while retaining values. Trusted-ID data keeps its ID.
func (s *Session) Renew(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.rotate
	s.rotate = !s.bound
	_, err := s.save(ctx)
	if err != nil {
		s.rotate = previous
	}
	return err
}

// save invalidates the old credential before storing a replacement. A failure
// saving the replacement leaves the old token invalid; callers must reauthenticate.
func (s *Session) save(ctx context.Context) (string, error) {
	if s.destroyed {
		return "", ErrInvalidated
	}
	ctx, cancel := context.WithTimeout(ctx, s.provider.options.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !s.record.ExpiresAt.After(time.Now()) {
		return "", ErrNotFound
	}
	if !s.dirty && !s.rotate && s.token != "" {
		return s.token, nil
	}
	token, key := s.token, s.key
	if !s.bound && (token == "" || s.rotate) {
		var err error
		token, err = s.provider.options.Tokens.Generate(ctx, s.record.ExpiresAt)
		if err != nil {
			return "", fmt.Errorf("generate session token: %w", err)
		}
		if token == "" || len(token) > 4096 || token == s.token {
			return "", ErrInvalidToken
		}
		if err = s.provider.options.Tokens.Validate(ctx, token); err != nil {
			return "", fmt.Errorf("%w: generated token", ErrInvalidToken)
		}
		key = s.provider.key("token", token)
	}
	if s.key != "" && key != s.key {
		if err := s.provider.options.Store.Delete(ctx, s.key); err != nil {
			return "", fmt.Errorf("rotate session: %w", err)
		}
		// If the following save fails, this handle must not resurrect the old key.
		s.destroyed = true
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := s.provider.options.Store.Save(ctx, key, s.record); err != nil {
		return "", fmt.Errorf("save session: %w", err)
	}

	s.credentialChanged = s.credentialChanged || token != s.token
	s.destroyed = false
	s.token, s.key, s.dirty, s.rotate = token, key, false, false
	return token, nil
}

// Invalidate deletes persisted state and prevents this handle from saving again.
func (s *Session) Invalidate(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, s.provider.options.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.key != "" {
		if err := s.provider.options.Store.Delete(ctx, s.key); err != nil {
			return fmt.Errorf("invalidate session: %w", err)
		}
	}
	s.destroyed = true
	s.record.Values = map[string]string{}
	s.record.Flash = map[string]string{}
	s.flashed = nil
	return nil
}
