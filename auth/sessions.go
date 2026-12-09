package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/internal/sqltime"
	"github.com/go-hypercube/go-hypercube/session"
)

// primaryPayload retains the primary login proof while a second factor is pending.
type primaryPayload struct {
	// Method records the verified primary authentication method.
	Method string
	// Options preserves the authorized login settings.
	Options LoginOptions
	// AuthenticatedAt records primary authentication time.
	AuthenticatedAt time.Time
}

// validLoginOptions checks that the requested guard and policy are enabled.
func (s *Service) validLoginOptions(o LoginOptions) error {
	if o.Guard != SessionGuard && o.Guard != BearerGuard {
		return ErrInvalidInput
	}
	if o.Guard == SessionGuard && !s.options.Web || o.Guard == BearerGuard && !s.options.API {
		return ErrDisabled
	}
	return nil
}

// finishPrimary either requests MFA or issues a grant after primary authentication.
func (s *Service) finishPrimary(ctx context.Context, r Repository, user User, method string, options LoginOptions) (Result, error) {
	factor, e := r.GetFactor(user.ID)
	if e != nil && !errors.Is(e, ErrNotFound) {
		return Result{}, e
	}
	required := s.options.MFA == MFARequired
	if s.options.RequireMFA != nil {
		required = required || s.options.RequireMFA(ctx, user)
	}
	next := ""
	if e == nil && factor.Confirmed {
		next = "mfa"
	} else if required {
		next = "enroll_mfa"
	}
	if next != "" {
		token, e := s.challenge(r, next, user.ID, "", primaryPayload{method, options, s.now()})
		return Result{Challenge: token, Next: next, ExpiresAt: sqltime.Pointer(s.now().Add(s.options.ChallengeLifetime))}, e
	}
	return s.issueGrant(ctx, r, user.ID, method, options, s.now(), nil)
}

// issueGrant creates the authoritative grant and optional API credentials.
func (s *Service) issueGrant(ctx context.Context, r Repository, userID, method string, options LoginOptions, authenticatedAt time.Time, mfaAt *time.Time) (Result, error) {
	user, e := r.GetUser(userID)
	if e != nil {
		return Result{}, e
	}
	if user.DisabledAt != nil {
		return Result{}, ErrForbidden
	}
	if s.options.AllowLogin != nil {
		if e = s.options.AllowLogin(ctx, user); e != nil {
			return Result{}, ErrForbidden
		}
	}
	id, e := randomToken()
	if e != nil {
		return Result{}, e
	}
	lifetime := s.options.SessionLifetime
	if options.Guard == BearerGuard {
		lifetime = s.options.RefreshLifetime
	} else if options.Remember {
		lifetime = s.options.RememberLifetime
	}
	grant := Grant{ID: id, UserID: userID, Kind: options.Guard, Method: method, CreatedAt: s.now(), AuthenticatedAt: authenticatedAt, MFAAt: mfaAt, ExpiresAt: sqltime.Normalize(s.now().Add(lifetime))}
	if e = r.SaveGrant(grant); e != nil {
		return Result{}, e
	}
	p := principal(grant)
	result := Result{Principal: &p, ExpiresAt: sqltime.Pointer(grant.ExpiresAt)}
	if options.Guard == BearerGuard {
		result.Tokens, e = s.tokenPair(ctx, r, grant)
	}
	return result, e
}

// principal projects a grant into request authentication metadata.
func principal(g Grant) Principal {
	return Principal{UserID: g.UserID, SessionID: g.ID, Method: g.Method, AuthenticatedAt: g.AuthenticatedAt, MFAVerifiedAt: g.MFAAt}
}

// tokenPair issues an access credential and an opaque single-use refresh credential.
func (s *Service) tokenPair(ctx context.Context, r Repository, grant Grant) (*TokenPair, error) {
	expiry := sqltime.Normalize(s.now().Add(s.options.AccessLifetime))
	if grant.ExpiresAt.Before(expiry) {
		expiry = grant.ExpiresAt
	}
	access, e := s.options.AccessTokens.Generate(ctx, expiry)
	if e != nil {
		return nil, e
	}
	if access == "" || len(access) > 4096 {
		return nil, fmt.Errorf("generate access credential: %w", session.ErrInvalidToken)
	}
	if e = s.options.AccessTokens.Validate(ctx, access); e != nil {
		return nil, e
	}
	refresh, e := randomToken()
	if e != nil {
		return nil, e
	}
	if e = r.SaveToken(Token{ID: digest(access), GrantID: grant.ID, Kind: "access", ExpiresAt: expiry}); e != nil {
		return nil, e
	}
	if e = r.SaveToken(Token{ID: digest(refresh), GrantID: grant.ID, Kind: "refresh", ExpiresAt: grant.ExpiresAt}); e != nil {
		return nil, e
	}
	return &TokenPair{access, refresh, "Bearer", int64(expiry.Sub(s.now()) / time.Second)}, nil
}

// activeGrant checks expiry, revocation, account status, and current MFA policy.
func (s *Service) activeGrant(ctx context.Context, r Repository, id string) (Grant, error) {
	g, e := r.GetGrant(id)
	if errors.Is(e, ErrNotFound) {
		return g, ErrUnauthenticated
	}
	if e != nil {
		return g, e
	}
	if g.RevokedAt != nil || !g.ExpiresAt.After(s.now()) {
		return g, ErrUnauthenticated
	}
	user, e := r.GetUser(g.UserID)
	if e != nil {
		return g, e
	}
	if user.DisabledAt != nil {
		return g, ErrUnauthenticated
	}
	required := s.options.MFA == MFARequired
	if s.options.RequireMFA != nil {
		required = required || s.options.RequireMFA(ctx, user)
	}
	factor, err := r.GetFactor(user.ID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return g, err
	}
	required = required || err == nil && factor.Confirmed
	if required && g.MFAAt == nil {
		return g, ErrUnauthenticated
	}
	return g, nil
}

// AuthenticateSession validates an authoritative browser grant ID.
func (s *Service) AuthenticateSession(ctx context.Context, id string) (Principal, error) {
	var p Principal
	e := s.store.Transact(ctx, func(r Repository) error {
		g, e := s.activeGrant(ctx, r, id)
		if e != nil {
			return e
		}
		if g.Kind != SessionGuard {
			return ErrUnauthenticated
		}
		p = principal(g)
		return nil
	})
	return p, e
}

// AuthenticateToken validates an access credential and its authoritative API grant.
func (s *Service) AuthenticateToken(ctx context.Context, value string) (Principal, error) {
	if len(value) > 4096 || value == "" {
		return Principal{}, ErrUnauthenticated
	}
	if err := s.options.AccessTokens.Validate(ctx, value); err != nil {
		return Principal{}, ErrUnauthenticated
	}
	var p Principal
	e := s.store.Transact(ctx, func(r Repository) error {
		t, e := r.GetToken(digest(value))
		if errors.Is(e, ErrNotFound) {
			return ErrUnauthenticated
		}
		if e != nil {
			return e
		}
		if t.Kind != "access" || !t.ExpiresAt.After(s.now()) || t.UsedAt != nil {
			return ErrUnauthenticated
		}
		g, e := s.activeGrant(ctx, r, t.GrantID)
		if e != nil {
			return e
		}
		if g.Kind != BearerGuard {
			return ErrUnauthenticated
		}
		p = principal(g)
		return nil
	})
	return p, e
}

// Refresh rotates single-use refresh credentials and revokes a grant on replay.
func (s *Service) Refresh(ctx context.Context, value string) (TokenPair, error) {
	if !s.options.API {
		return TokenPair{}, ErrDisabled
	}
	var pair *TokenPair
	e := s.mutate(ctx, func(r Repository) error {
		t, e := r.GetToken(digest(value))
		if errors.Is(e, ErrNotFound) {
			return ErrUnauthenticated
		}
		if e != nil {
			return e
		}
		if t.Kind != "refresh" || !t.ExpiresAt.After(s.now()) {
			return ErrUnauthenticated
		}
		g, e := s.activeGrant(ctx, r, t.GrantID)
		if e != nil {
			return e
		}
		if g.Kind != BearerGuard {
			return ErrUnauthenticated
		}
		if t.UsedAt != nil {
			g.RevokedAt = sqltime.Pointer(s.now())
			if e = r.SaveGrant(g); e != nil {
				return e
			}
			return ErrUnauthenticated
		}
		t.UsedAt = sqltime.Pointer(s.now())
		if e = r.SaveToken(t); e != nil {
			return e
		}
		pair, e = s.tokenPair(ctx, r, g)
		return e
	})
	if e != nil {
		return TokenPair{}, e
	}
	return *pair, nil
}

// Sessions lists grants belonging to the authenticated account.
func (s *Service) Sessions(ctx context.Context, p Principal) ([]Grant, error) {
	var out []Grant
	e := s.store.Transact(ctx, func(r Repository) error {
		g, e := s.activeGrant(ctx, r, p.SessionID)
		if e != nil {
			return e
		}
		if g.UserID != p.UserID {
			return ErrForbidden
		}
		all, e := r.Grants(g.UserID)
		if e != nil {
			return e
		}
		out = []Grant{}
		for _, v := range all {
			if v.RevokedAt == nil && v.ExpiresAt.After(s.now()) {
				out = append(out, v)
			}
		}
		return nil
	})
	return out, e
}

// Logout revokes the principal's current grant.
func (s *Service) Logout(ctx context.Context, p Principal) error {
	return s.RevokeSession(ctx, p, p.SessionID)
}

// RevokeSession revokes a selected grant owned by the authenticated account.
func (s *Service) RevokeSession(ctx context.Context, p Principal, id string) error {
	err := s.mutate(ctx, func(r Repository) error {
		current, e := s.activeGrant(ctx, r, p.SessionID)
		if e != nil {
			return e
		}
		if current.UserID != p.UserID {
			return ErrForbidden
		}
		target, e := r.GetGrant(id)
		if errors.Is(e, ErrNotFound) {
			return ErrNotFound
		}
		if e != nil {
			return e
		}
		if target.UserID != current.UserID {
			return ErrNotFound
		}
		target.RevokedAt = sqltime.Pointer(s.now())
		return r.SaveGrant(target)
	})
	if err == nil {
		s.event(ctx, "session_revoked", p.UserID, id, "")
	}
	return err
}

// revokeAll revokes every grant owned by an account.
func (s *Service) revokeAll(r Repository, userID string) error {
	grants, e := r.Grants(userID)
	if e != nil {
		return e
	}
	for _, g := range grants {
		if g.RevokedAt == nil {
			g.RevokedAt = sqltime.Pointer(s.now())
			if e = r.SaveGrant(g); e != nil {
				return e
			}
		}
	}
	return r.DeleteChallenges(userID)
}

// LogoutEverywhere revokes all grants belonging to the authenticated account.
func (s *Service) LogoutEverywhere(ctx context.Context, p Principal) error {
	err := s.mutate(ctx, func(r Repository) error {
		g, e := s.activeGrant(ctx, r, p.SessionID)
		if e != nil {
			return e
		}
		if g.UserID != p.UserID {
			return ErrForbidden
		}
		return s.revokeAll(r, g.UserID)
	})
	if err == nil {
		s.event(ctx, "sessions_revoked", p.UserID, "", "")
	}
	return err
}

// DisableUser is a trusted service operation. Applications must authorize the
// caller; the plugin intentionally exposes no public administrative route.
func (s *Service) DisableUser(ctx context.Context, id string) error {
	e := s.mutate(ctx, func(r Repository) error {
		u, e := r.GetUser(id)
		if e != nil {
			return e
		}
		now := s.now()
		u.DisabledAt = &now
		u.UpdatedAt = now
		if e = r.SaveUser(u); e != nil {
			return e
		}
		return s.revokeAll(r, id)
	})
	if e == nil {
		s.event(ctx, "user_disabled", id, "", "")
	}
	return e
}

// recent loads an active grant and enforces the reauthentication window.
func (s *Service) recent(ctx context.Context, r Repository, p Principal) (Grant, error) {
	g, e := s.activeGrant(ctx, r, p.SessionID)
	if e != nil {
		return g, e
	}
	if g.UserID != p.UserID {
		return g, ErrForbidden
	}
	if !g.AuthenticatedAt.After(sqltime.Normalize(s.now().Add(-s.options.RecentLifetime))) {
		return g, ErrForbidden
	}
	f, e := r.GetFactor(g.UserID)
	if e != nil && !errors.Is(e, ErrNotFound) {
		return g, e
	}
	if e == nil && f.Confirmed && (g.MFAAt == nil || !g.MFAAt.After(sqltime.Normalize(s.now().Add(-s.options.RecentLifetime)))) {
		return g, ErrForbidden
	}
	return g, nil
}

// CheckRecent checks whether the principal's active grant authenticated recently.
func (s *Service) CheckRecent(ctx context.Context, p Principal) error {
	return s.store.Transact(ctx, func(r Repository) error { _, e := s.recent(ctx, r, p); return e })
}

// ConfirmPassword reauthenticates a grant using its password and any required second factor.
func (s *Service) ConfirmPassword(ctx context.Context, p Principal, password, code string) (Principal, error) {
	var credential Password
	var credentialErr error
	e := s.mutate(ctx, func(r Repository) error {
		g, e := s.activeGrant(ctx, r, p.SessionID)
		if e != nil {
			return e
		}
		if g.UserID != p.UserID {
			return ErrForbidden
		}
		credential, credentialErr = r.GetPassword(g.UserID)
		// A missing password still consumes an authenticated confirmation attempt.
		if errors.Is(credentialErr, ErrNotFound) {
			return nil
		}
		return credentialErr
	})
	if e != nil {
		return Principal{}, e
	}
	if e = s.loginLimits(ctx, "confirm:"+p.UserID, p.SessionID); e != nil {
		return Principal{}, e
	}
	if credentialErr != nil {
		return Principal{}, credentialErr
	}
	ok, e := s.verifyPassword(ctx, password, credential.Hash)
	if e != nil {
		return Principal{}, e
	}
	if !ok {
		return Principal{}, ErrInvalidCredentials
	}
	var out Principal
	e = s.mutate(ctx, func(r Repository) error {
		g, e := s.activeGrant(ctx, r, p.SessionID)
		if e != nil {
			return e
		}
		current, e := r.GetPassword(g.UserID)
		if e != nil {
			return e
		}
		if current.Hash != credential.Hash {
			return ErrInvalidCredentials
		}
		f, e := r.GetFactor(g.UserID)
		if e != nil && !errors.Is(e, ErrNotFound) {
			return e
		}
		if e == nil && f.Confirmed {
			if e = s.verifyFactor(r, &f, code, false); e != nil {
				return e
			}
			g.MFAAt = sqltime.Pointer(s.now())
		}
		g.AuthenticatedAt = s.now()
		if e = r.SaveGrant(g); e != nil {
			return e
		}
		out = principal(g)
		return nil
	})
	return out, e
}

// ChangePassword updates a password after recent authentication.
func (s *Service) ChangePassword(ctx context.Context, p Principal, password string) error {
	if !validPassword(password) {
		return ErrInvalidInput
	}
	if e := s.CheckRecent(ctx, p); e != nil {
		return e
	}
	hash, e := s.hash(ctx, password)
	if e != nil {
		return e
	}
	e = s.mutate(ctx, func(r Repository) error {
		g, e := s.recent(ctx, r, p)
		if e != nil {
			return e
		}
		ids, e := r.Identifiers(g.UserID)
		if e != nil {
			return e
		}
		if len(ids) == 0 {
			return ErrForbidden
		}
		if e = r.SavePassword(Password{g.UserID, hash, s.now()}); e != nil {
			return e
		}
		return s.revokeAll(r, g.UserID)
	})
	if e == nil {
		s.event(ctx, "password_changed", p.UserID, "", "password")
	}
	return e
}

// BeginIdentifierChange starts proof for adding or replacing a login identifier.
func (s *Service) BeginIdentifierChange(ctx context.Context, p Principal, kind IdentifierKind, value, oldID string) (string, error) {
	if !s.kindEnabled(kind) {
		return "", ErrDisabled
	}
	value, e := Normalize(kind, value)
	if e != nil {
		return "", e
	}
	if e = s.CheckRecent(ctx, p); e != nil {
		return "", e
	}
	if e = limit(ctx, s.rates.resend, "identifier-send:"+p.UserID); e != nil {
		return "", e
	}
	if e = limit(ctx, s.rates.resend, "send:"+identifierID(kind, value)); e != nil {
		return "", e
	}
	code, e := randomCode()
	if e != nil {
		return "", e
	}
	var token string
	e = s.mutate(ctx, func(r Repository) error {
		g, e := s.recent(ctx, r, p)
		if e != nil {
			return e
		}
		if oldID != "" {
			old, e := r.GetIdentifier(oldID)
			if e != nil {
				return e
			}
			if old.UserID != g.UserID {
				return ErrForbidden
			}
		}
		if _, e = r.GetIdentifier(identifierID(kind, value)); e == nil {
			return ErrConflict
		} else if !errors.Is(e, ErrNotFound) {
			return e
		}
		token, e = s.challenge(r, "identifier", g.UserID, code, identityPayload{kind, value, oldID})
		return e
	})
	if e != nil {
		return "", e
	}
	if e = s.queueMessage(ctx, Message{Kind: kind, To: value, Purpose: "identifier verification", Code: code}); e != nil {
		return "", e
	}
	return token, nil
}

// CompleteIdentifierChange consumes verification proof and applies the identifier change.
func (s *Service) CompleteIdentifierChange(ctx context.Context, p Principal, token, code string) error {
	err := s.mutate(ctx, func(r Repository) error {
		g, e := s.recent(ctx, r, p)
		if e != nil {
			return e
		}
		c, e := s.readChallenge(r, token, "identifier")
		if e != nil {
			return e
		}
		if c.UserID != g.UserID {
			return ErrForbidden
		}
		if e = s.checkCode(r, &c, code); e != nil {
			return e
		}
		var payload identityPayload
		if e = json.Unmarshal([]byte(c.Payload), &payload); e != nil {
			return e
		}
		id := identifierID(payload.Kind, payload.Value)
		if _, e = r.GetIdentifier(id); e == nil {
			return ErrConflict
		} else if !errors.Is(e, ErrNotFound) {
			return e
		}
		if payload.OldID != "" {
			old, e := r.GetIdentifier(payload.OldID)
			if e != nil {
				return e
			}
			if old.UserID != g.UserID {
				return ErrForbidden
			}
		}
		if e = r.SaveIdentifier(Identifier{id, g.UserID, payload.Kind, payload.Value, sqltime.Pointer(s.now())}); e != nil {
			return e
		}
		if payload.OldID != "" {
			if e = r.DeleteIdentifier(payload.OldID); e != nil {
				return e
			}
		}
		return s.revokeAll(r, g.UserID)
	})
	if err == nil {
		s.event(ctx, "identifier_changed", p.UserID, "", "")
	}
	return err
}

// RemoveIdentifier removes an owned identifier while preserving another enabled login method.
func (s *Service) RemoveIdentifier(ctx context.Context, p Principal, id string) error {
	err := s.mutate(ctx, func(r Repository) error {
		g, e := s.recent(ctx, r, p)
		if e != nil {
			return e
		}
		identifier, e := r.GetIdentifier(id)
		if e != nil {
			return e
		}
		if identifier.UserID != g.UserID {
			return ErrNotFound
		}
		usable, e := s.hasOtherLogin(r, g.UserID, id, "")
		if e != nil {
			return e
		}
		if !usable {
			return ErrLastMethod
		}
		if e = r.DeleteIdentifier(id); e != nil {
			return e
		}
		return s.revokeAll(r, g.UserID)
	})
	if err == nil {
		s.event(ctx, "identifier_removed", p.UserID, "", "")
	}
	return err
}

// hasOtherLogin checks for another usable password identifier or external account.
func (s *Service) hasOtherLogin(r Repository, userID, excludedIdentifier, excludedExternal string) (bool, error) {
	_, e := r.GetPassword(userID)
	if e != nil && !errors.Is(e, ErrNotFound) {
		return false, e
	}
	if e == nil {
		identifiers, e := r.Identifiers(userID)
		if e != nil {
			return false, e
		}
		for _, identifier := range identifiers {
			if identifier.ID != excludedIdentifier && s.kindEnabled(identifier.Kind) {
				return true, nil
			}
		}
	}
	external, e := r.Externals(userID)
	if e != nil {
		return false, e
	}
	for _, account := range external {
		if account.ID != excludedExternal && s.options.Providers[account.Provider] != nil {
			return true, nil
		}
	}
	return false, nil
}

// SessionData opens data only after rechecking the principal's active grant.
// The stable grant ID preserves values across access-token refreshes.
func (s *Service) SessionData(ctx context.Context, p Principal) (*session.Session, error) {
	if s.options.Sessions == nil {
		return nil, ErrUnavailable
	}
	var expiry time.Time
	err := s.store.Transact(ctx, func(r Repository) error {
		g, err := s.activeGrant(ctx, r, p.SessionID)
		if err != nil {
			return err
		}
		if g.UserID != p.UserID {
			return ErrForbidden
		}
		expiry = g.ExpiresAt
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.options.Sessions.OpenID(ctx, p.SessionID, expiry)
}
