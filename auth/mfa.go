package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/internal/sqltime"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

// verifyFactor checks a TOTP or recovery code and records its consumption.
func (s *Service) verifyFactor(r Repository, f *Factor, code string, recovery bool) error {
	if !f.Confirmed {
		return ErrInvalidChallenge
	}
	if recovery {
		id := digest(f.ID + ":" + code)
		stored, e := r.GetRecovery(id)
		if errors.Is(e, ErrNotFound) {
			return ErrInvalidChallenge
		}
		if e != nil {
			return e
		}
		if stored.UserID != f.ID {
			return ErrInvalidChallenge
		}
		return r.DeleteRecovery(id)
	}
	secret, e := s.decrypt(f.Secret, "totp:"+f.ID)
	if e != nil {
		return e
	}
	step := s.now().Unix() / 30
	for _, candidate := range []int64{step, step - 1, step + 1} {
		if candidate <= f.LastStep {
			continue
		}
		valid, e := totp.ValidateCustom(code, secret, time.Unix(candidate*30, 0), totp.ValidateOpts{Period: 30, Skew: 0, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if e != nil {
			return ErrInvalidChallenge
		}
		if valid {
			f.LastStep = candidate
			return r.SaveFactor(*f)
		}
	}
	return ErrInvalidChallenge
}

// CompleteMFA finishes a pending login after verifying its second factor.
func (s *Service) CompleteMFA(ctx context.Context, token, code string, recovery bool) (Result, error) {
	var out Result
	e := s.mutate(ctx, func(r Repository) error {
		c, e := s.readChallenge(r, token, "mfa")
		if e != nil {
			return e
		}
		user, e := r.GetUser(c.UserID)
		if e != nil {
			return e
		}
		if user.DisabledAt != nil {
			return ErrForbidden
		}
		if s.options.AllowLogin != nil {
			if e = s.options.AllowLogin(ctx, user); e != nil {
				return ErrForbidden
			}
		}
		f, e := r.GetFactor(c.UserID)
		if errors.Is(e, ErrNotFound) {
			return ErrInvalidChallenge
		}
		if e != nil {
			return e
		}
		if e = s.verifyFactor(r, &f, code, recovery); e != nil {
			if errors.Is(e, ErrInvalidChallenge) {
				c.Attempts++
				if saveErr := r.SaveChallenge(c); saveErr != nil {
					return saveErr
				}
			}
			return e
		}
		var payload primaryPayload
		if e = json.Unmarshal([]byte(c.Payload), &payload); e != nil {
			return e
		}
		if e = r.DeleteChallenge(c.ID); e != nil {
			return e
		}
		out, e = s.issueGrant(ctx, r, c.UserID, payload.Method, payload.Options, payload.AuthenticatedAt, sqltime.Pointer(s.now()))
		return e
	})
	if e == nil {
		s.event(ctx, "authenticated", resultUser(out), out.Principal.SessionID, out.Principal.Method)
	}
	return out, e
}

// enrollmentOwner accepts either a full recent session or a restricted primary
// authentication challenge. A supplied challenge takes precedence over the session
// and can only enroll MFA, not read data.
func (s *Service) enrollmentOwner(ctx context.Context, r Repository, p *Principal, token string) (string, error) {
	if p != nil && token == "" {
		g, e := s.recent(ctx, r, *p)
		return g.UserID, e
	}
	c, e := s.readChallenge(r, token, "enroll_mfa")
	if e != nil {
		return "", e
	}
	user, e := r.GetUser(c.UserID)
	if e != nil {
		return "", e
	}
	if user.DisabledAt != nil {
		return "", ErrForbidden
	}
	return c.UserID, nil
}

// BeginMFAEnrollment starts TOTP enrollment for an authorized user or enrollment challenge.
func (s *Service) BeginMFAEnrollment(ctx context.Context, p *Principal, token string) (Enrollment, error) {
	if s.options.MFA == MFADisabled {
		return Enrollment{}, ErrDisabled
	}
	var out Enrollment
	e := s.mutate(ctx, func(r Repository) error {
		userID, e := s.enrollmentOwner(ctx, r, p, token)
		if e != nil {
			return e
		}
		existing, e := r.GetFactor(userID)
		if e != nil && !errors.Is(e, ErrNotFound) {
			return e
		}
		if e == nil && existing.Confirmed {
			return ErrConflict
		}
		key, e := totp.Generate(totp.GenerateOpts{Issuer: s.options.Issuer, AccountName: userID, SecretSize: 20, Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if e != nil {
			return e
		}
		encrypted, e := s.encrypt(key.Secret(), "totp:"+userID)
		if e != nil {
			return e
		}
		if e = r.SaveFactor(Factor{ID: userID, Secret: encrypted, LastStep: -1}); e != nil {
			return e
		}
		out = Enrollment{key.Secret(), key.URL()}
		return nil
	})
	return out, e
}

// recoveryCodes replaces a user's recovery codes and returns their cleartext values once.
func (s *Service) recoveryCodes(r Repository, userID string) ([]string, error) {
	if e := r.DeleteRecoveries(userID); e != nil {
		return nil, e
	}
	codes := make([]string, 10)
	for i := range codes {
		token, e := randomToken()
		if e != nil {
			return nil, e
		}
		codes[i] = token
		if e = r.SaveRecovery(RecoveryCode{digest(userID + ":" + token), userID}); e != nil {
			return nil, e
		}
	}
	return codes, nil
}

// EnrollmentResult returns the completed enrollment and newly issued recovery codes.
type EnrollmentResult struct {
	// Result describes the resulting authentication state.
	Result
	// RecoveryCodes must be shown to the user once and stored securely by them.
	RecoveryCodes []string `json:"recovery_codes"`
}

// ConfirmMFAEnrollment verifies the first TOTP and enables the enrolled factor.
func (s *Service) ConfirmMFAEnrollment(ctx context.Context, p *Principal, token, code string) (EnrollmentResult, error) {
	if s.options.MFA == MFADisabled {
		return EnrollmentResult{}, ErrDisabled
	}
	var owner string
	e := s.store.Transact(ctx, func(r Repository) error {
		var err error
		owner, err = s.enrollmentOwner(ctx, r, p, token)
		return err
	})
	if e != nil {
		return EnrollmentResult{}, e
	}
	if e = limit(ctx, s.rates.enrollment, "mfa-enroll:"+owner); e != nil {
		return EnrollmentResult{}, e
	}
	var out EnrollmentResult
	e = s.mutate(ctx, func(r Repository) error {
		userID, e := s.enrollmentOwner(ctx, r, p, token)
		if e != nil {
			return e
		}
		if userID != owner {
			return ErrInvalidChallenge
		}
		f, e := r.GetFactor(userID)
		if errors.Is(e, ErrNotFound) {
			return ErrInvalidChallenge
		}
		if e != nil {
			return e
		}
		if f.Confirmed {
			return ErrConflict
		}
		f.Confirmed = true
		if e = s.verifyFactor(r, &f, code, false); e != nil {
			return e
		}
		var payload primaryPayload
		if token != "" {
			c, e := s.readChallenge(r, token, "enroll_mfa")
			if e != nil {
				return e
			}
			if e = json.Unmarshal([]byte(c.Payload), &payload); e != nil {
				return e
			}
		}
		out.RecoveryCodes, e = s.recoveryCodes(r, userID)
		if e != nil {
			return e
		}
		// Enrollment invalidates old grants and pending primary-auth challenges.
		if e = s.revokeAll(r, userID); e != nil {
			return e
		}
		if token != "" {
			out.Result, e = s.issueGrant(ctx, r, userID, payload.Method, payload.Options, payload.AuthenticatedAt, sqltime.Pointer(s.now()))
		}
		return e
	})
	return out, e
}

// RegenerateRecoveryCodes replaces recovery codes after checking recent authentication.
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, p Principal) ([]string, error) {
	var out []string
	e := s.mutate(ctx, func(r Repository) error {
		g, e := s.recent(ctx, r, p)
		if e != nil {
			return e
		}
		f, e := r.GetFactor(g.UserID)
		if e != nil {
			return e
		}
		if !f.Confirmed {
			return ErrForbidden
		}
		out, e = s.recoveryCodes(r, g.UserID)
		return e
	})
	return out, e
}

// DisableMFA removes the factor when policy permits and authentication is recent.
func (s *Service) DisableMFA(ctx context.Context, p Principal) error {
	err := s.mutate(ctx, func(r Repository) error {
		g, e := s.recent(ctx, r, p)
		if e != nil {
			return e
		}
		user, e := r.GetUser(g.UserID)
		if e != nil {
			return e
		}
		if s.options.MFA == MFARequired || (s.options.RequireMFA != nil && s.options.RequireMFA(ctx, user)) {
			return ErrForbidden
		}
		if e = r.DeleteFactor(g.UserID); e != nil {
			return e
		}
		if e = r.DeleteRecoveries(g.UserID); e != nil {
			return e
		}
		return s.revokeAll(r, g.UserID)
	})
	if err == nil {
		s.event(ctx, "mfa_disabled", p.UserID, "", "")
	}
	return err
}

// RequireVerified requires an active grant and a verified identifier of the requested kind.
func (s *Service) RequireVerified(ctx context.Context, p Principal, kind IdentifierKind) error {
	return s.store.Transact(ctx, func(r Repository) error {
		g, e := s.activeGrant(ctx, r, p.SessionID)
		if e != nil {
			return e
		}
		if g.UserID != p.UserID {
			return ErrForbidden
		}
		ids, e := r.Identifiers(g.UserID)
		if e != nil {
			return e
		}
		for _, id := range ids {
			if (kind == "" || id.Kind == kind) && id.VerifiedAt != nil {
				return nil
			}
		}
		return fmt.Errorf("%w: verified identifier required", ErrForbidden)
	})
}
