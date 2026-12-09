package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"time"

	"github.com/google/uuid"
)

// OAuthOptions selects the login, linking, and browser or mobile OAuth flow.
type OAuthOptions struct {
	// Login selects the resulting guard and request policy inputs.
	Login LoginOptions
	// BrowserBinding is a random value kept in the initiating browser session.
	BrowserBinding string
	// Mobile redirects require a client-created S256 challenge.
	MobileRedirect, MobileChallenge string
	// LinkTo optionally identifies an authenticated account to link.
	LinkTo *Principal
	// Reauthenticate requests fresh provider authentication.
	Reauthenticate bool
}

// OAuthStart contains the provider authorization URL.
type OAuthStart struct {
	// URL is the URL to which the client should navigate.
	URL string `json:"url"`
}

// oauthPayload stores the pending browser or mobile OAuth exchange.
type oauthPayload struct {
	// Provider names the adapter; Nonce and Verifier bind the exchange; RedirectURI is the callback; Binding hashes browser proof; MobileRedirect and MobileChallenge bind app completion.
	Provider, Nonce, Verifier, RedirectURI, Binding, MobileRedirect, MobileChallenge string
	// Login preserves the authorized login settings.
	Login LoginOptions
	// LinkTo preserves the account selected for linking.
	LinkTo *Principal
	// Code contains the encrypted provider authorization code.
	Code string
}

// pkce computes the S256 challenge for a PKCE verifier.
func pkce(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// BeginOAuth creates a bound OAuth challenge and returns the authorization URL.
func (s *Service) BeginOAuth(ctx context.Context, provider string, options OAuthOptions) (OAuthStart, error) {
	adapter, ok := s.options.Providers[provider]
	if !ok {
		return OAuthStart{}, ErrDisabled
	}
	if e := s.validLoginOptions(options.Login); e != nil {
		return OAuthStart{}, e
	}
	if options.MobileRedirect != "" {
		decoded, e := base64.RawURLEncoding.DecodeString(options.MobileChallenge)
		if options.Login.Guard != BearerGuard || e != nil || len(decoded) != 32 || !slices.Contains(s.options.MobileRedirects, options.MobileRedirect) {
			return OAuthStart{}, ErrInvalidInput
		}
	} else if options.Login.Guard != SessionGuard || len(options.BrowserBinding) < 32 {
		return OAuthStart{}, ErrInvalidInput
	}
	if options.LinkTo != nil {
		if e := s.CheckRecent(ctx, *options.LinkTo); e != nil {
			return OAuthStart{}, e
		}
	}
	if e := s.loginLimits(ctx, "oauth:"+provider+":"+options.Login.IP, options.Login.IP); e != nil {
		return OAuthStart{}, e
	}
	nonce, e := randomToken()
	if e != nil {
		return OAuthStart{}, e
	}
	verifier, e := randomToken()
	if e != nil {
		return OAuthStart{}, e
	}
	payload := oauthPayload{Provider: provider, Nonce: nonce, Verifier: verifier, RedirectURI: s.options.BaseURL + s.options.APIPrefix + "/callbacks/" + provider, Binding: digest(options.BrowserBinding), MobileRedirect: options.MobileRedirect, MobileChallenge: options.MobileChallenge, Login: options.Login, LinkTo: options.LinkTo}
	payload.Verifier, e = s.encrypt(verifier, "oauth-verifier:"+nonce)
	if e != nil {
		return OAuthStart{}, e
	}
	var state string
	e = s.mutate(ctx, func(r Repository) error {
		userID := ""
		if options.LinkTo != nil {
			if _, e := s.recent(ctx, r, *options.LinkTo); e != nil {
				return e
			}
			userID = options.LinkTo.UserID
		}
		var e error
		state, e = s.challenge(r, "oauth", userID, "", payload)
		return e
	})
	if e != nil {
		return OAuthStart{}, e
	}
	address, e := adapter.AuthorizationURL(ctx, AuthorizationRequest{state, nonce, verifier, payload.RedirectURI, options.Reauthenticate || options.LinkTo != nil})
	if e != nil {
		return OAuthStart{}, e
	}
	return OAuthStart{address}, nil
}

// CaptureOAuth receives cross-site provider callbacks without authenticating a
// browser. Completion must subsequently prove browser binding or app PKCE.
func (s *Service) CaptureOAuth(ctx context.Context, provider, state, code string) (string, error) {
	if _, ok := s.options.Providers[provider]; !ok {
		return "", ErrDisabled
	}
	if code == "" || len(code) > 4096 {
		return "", ErrInvalidCredentials
	}
	var target string
	e := s.mutate(ctx, func(r Repository) error {
		c, e := s.readChallenge(r, state, "oauth")
		if e != nil {
			return e
		}
		var payload oauthPayload
		if e = json.Unmarshal([]byte(c.Payload), &payload); e != nil {
			return e
		}
		if payload.Provider != provider {
			return ErrInvalidChallenge
		}
		// Authorization codes are confidential while waiting for browser/app proof.
		payload.Code, e = s.encrypt(code, "oauth-code:"+c.ID)
		if e != nil {
			return e
		}
		b, e := json.Marshal(payload)
		if e != nil {
			return e
		}
		c.Payload = string(b)
		c.Purpose = "oauth_return"
		if e = r.SaveChallenge(c); e != nil {
			return e
		}
		if payload.MobileRedirect != "" {
			u, e := url.Parse(payload.MobileRedirect)
			if e != nil {
				return e
			}
			q := u.Query()
			q.Set("code", state)
			u.RawQuery = q.Encode()
			target = u.String()
		} else {
			target = s.options.WebPrefix + "/oauth/complete?code=" + url.QueryEscape(state)
		}
		return nil
	})
	return target, e
}

// CompleteOAuth consumes a captured callback after browser binding or mobile PKCE verification.
func (s *Service) CompleteOAuth(ctx context.Context, token, browserBinding, mobileVerifier string) (Result, error) {
	var payload oauthPayload
	// Claim the exchange exactly once before external I/O. A network failure
	// requires a new authorization attempt; retrying must not replay a code.
	e := s.mutate(ctx, func(r Repository) error {
		c, e := s.readChallenge(r, token, "oauth_return")
		if e != nil {
			return e
		}
		if e = json.Unmarshal([]byte(c.Payload), &payload); e != nil {
			return e
		}
		if payload.MobileRedirect != "" {
			if len(mobileVerifier) < 43 || len(mobileVerifier) > 128 || pkce(mobileVerifier) != payload.MobileChallenge {
				return ErrInvalidChallenge
			}
		} else if browserBinding == "" || digest(browserBinding) != payload.Binding {
			return ErrInvalidChallenge
		}
		payload.Code, e = s.decrypt(payload.Code, "oauth-code:"+c.ID)
		if e != nil {
			return e
		}
		payload.Verifier, e = s.decrypt(payload.Verifier, "oauth-verifier:"+payload.Nonce)
		if e != nil {
			return e
		}
		// Keep a claimed row so credential changes can cancel an in-flight exchange.
		c.Purpose = "oauth_claimed"
		return r.SaveChallenge(c)
	})
	if e != nil {
		return Result{}, e
	}
	adapter, ok := s.options.Providers[payload.Provider]
	if !ok {
		return Result{}, ErrDisabled
	}
	exchangeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	identity, e := adapter.Exchange(exchangeCtx, ExternalProof{Code: payload.Code, Nonce: payload.Nonce, Verifier: payload.Verifier, RedirectURI: payload.RedirectURI})
	if e != nil {
		return Result{}, e
	}
	return s.completeExternal(ctx, token, "oauth_claimed", payload.Provider, identity, payload.Login, payload.LinkTo)
}

// nativePayload stores the pending native identity proof exchange.
type nativePayload struct {
	// Provider names the adapter; ClientID and Nonce bind the native proof.
	Provider, ClientID, Nonce string
	// Login preserves the authorized login settings.
	Login LoginOptions
	// LinkTo preserves the account selected for linking.
	LinkTo *Principal
}

// NativeChallenge supplies the proof challenge for a native sign-in flow.
type NativeChallenge struct {
	// Challenge identifies the pending exchange.
	Challenge string `json:"challenge"`
	// Nonce must be bound to the provider's identity proof.
	Nonce string `json:"nonce"`
	// NonceSHA256 supplies the nonce digest required by supported native clients.
	NonceSHA256 string `json:"nonce_sha256"`
}

// BeginNative starts an identity proof exchange for an allowed native client.
func (s *Service) BeginNative(ctx context.Context, provider, clientID, ip string, linkTo *Principal) (NativeChallenge, error) {
	if !s.options.API {
		return NativeChallenge{}, ErrDisabled
	}
	if _, ok := s.options.Providers[provider]; !ok {
		return NativeChallenge{}, ErrDisabled
	}
	if clientID == "" || len(clientID) > 512 {
		return NativeChallenge{}, ErrInvalidInput
	}
	if linkTo != nil {
		if e := s.CheckRecent(ctx, *linkTo); e != nil {
			return NativeChallenge{}, e
		}
	}
	if e := s.loginLimits(ctx, "native:"+provider+":"+ip, ip); e != nil {
		return NativeChallenge{}, e
	}
	nonce, e := randomToken()
	if e != nil {
		return NativeChallenge{}, e
	}
	var token string
	e = s.mutate(ctx, func(r Repository) error {
		userID := ""
		if linkTo != nil {
			if _, e := s.recent(ctx, r, *linkTo); e != nil {
				return e
			}
			userID = linkTo.UserID
		}
		var e error
		token, e = s.challenge(r, "native", userID, "", nativePayload{provider, clientID, nonce, LoginOptions{Guard: BearerGuard, IP: ip}, linkTo})
		return e
	})
	return NativeChallenge{token, nonce, digest(nonce)}, e
}

// CompleteNative verifies and consumes a native identity proof challenge.
func (s *Service) CompleteNative(ctx context.Context, token, idToken, code string) (Result, error) {
	var payload nativePayload
	e := s.mutate(ctx, func(r Repository) error {
		c, e := s.readChallenge(r, token, "native")
		if e != nil {
			return e
		}
		if e = json.Unmarshal([]byte(c.Payload), &payload); e != nil {
			return e
		}
		c.Purpose = "native_claimed"
		return r.SaveChallenge(c)
	})
	if e != nil {
		return Result{}, e
	}
	adapter, ok := s.options.Providers[payload.Provider]
	if !ok {
		return Result{}, ErrDisabled
	}
	verifyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	identity, e := adapter.VerifyNative(verifyCtx, ExternalProof{Code: code, IDToken: idToken, ClientID: payload.ClientID, Nonce: payload.Nonce})
	if e != nil {
		return Result{}, e
	}
	return s.completeExternal(ctx, token, "native_claimed", payload.Provider, identity, payload.Login, payload.LinkTo)
}

// completeExternal resolves a verified external identity into a login or account link.
func (s *Service) completeExternal(ctx context.Context, challenge, purpose, provider string, identity ExternalIdentity, options LoginOptions, linkTo *Principal) (Result, error) {
	if !validIdentity(identity) {
		return Result{}, ErrInvalidCredentials
	}
	var out Result
	e := s.mutate(ctx, func(r Repository) error {
		c, e := s.readChallenge(r, challenge, purpose)
		if e != nil {
			return e
		}
		id := externalID(provider, identity.Issuer, identity.Subject)
		account, e := r.GetExternal(id)
		exists := e == nil
		if e != nil && !errors.Is(e, ErrNotFound) {
			return e
		}
		var user User
		if linkTo != nil {
			g, e := s.recent(ctx, r, *linkTo)
			if e != nil {
				return e
			}
			if exists && account.UserID != g.UserID {
				return ErrConflict
			}
			account = ExternalAccount{id, g.UserID, provider, identity.Issuer, identity.Subject}
			if e = r.SaveExternal(account); e != nil {
				return e
			}
			if e = r.DeleteChallenge(c.ID); e != nil {
				return e
			}
			p := principal(g)
			out = Result{Principal: &p, Next: "linked"}
			return nil
		}
		if exists {
			user, e = r.GetUser(account.UserID)
			if e != nil {
				return e
			}
		} else {
			if !s.options.Registration {
				return ErrForbidden
			}
			if s.options.BeforeRegister != nil {
				if e = s.options.BeforeRegister(ctx, "", provider); e != nil {
					return ErrForbidden
				}
			}
			now := s.now()
			user = User{ID: uuid.NewString(), CreatedAt: now, UpdatedAt: now}
			if e = r.SaveUser(user); e != nil {
				return e
			}
			if e = r.SaveExternal(ExternalAccount{id, user.ID, provider, identity.Issuer, identity.Subject}); e != nil {
				return e
			}
		}
		if user.DisabledAt != nil {
			return ErrForbidden
		}
		if s.options.AllowLogin != nil {
			if e = s.options.AllowLogin(ctx, user); e != nil {
				return ErrForbidden
			}
		}
		if e = r.DeleteChallenge(c.ID); e != nil {
			return e
		}
		out, e = s.finishPrimary(ctx, r, user, provider, options)
		return e
	})
	if e == nil {
		s.event(ctx, "external_authenticated", resultUser(out), "", provider)
	}
	return out, e
}

// ExternalAccounts lists the external accounts owned by an authenticated principal.
func (s *Service) ExternalAccounts(ctx context.Context, p Principal) ([]ExternalAccount, error) {
	var out []ExternalAccount
	e := s.store.Transact(ctx, func(r Repository) error {
		g, e := s.activeGrant(ctx, r, p.SessionID)
		if e != nil {
			return e
		}
		if g.UserID != p.UserID {
			return ErrForbidden
		}
		out, e = r.Externals(g.UserID)
		return e
	})
	return out, e
}

// Unlink removes an external account while preserving another enabled login method.
func (s *Service) Unlink(ctx context.Context, p Principal, id string) error {
	err := s.mutate(ctx, func(r Repository) error {
		g, e := s.recent(ctx, r, p)
		if e != nil {
			return e
		}
		account, e := r.GetExternal(id)
		if e != nil {
			return e
		}
		if account.UserID != g.UserID {
			return ErrNotFound
		}
		usable, e := s.hasOtherLogin(r, g.UserID, "", id)
		if e != nil {
			return e
		}
		if !usable {
			return ErrLastMethod
		}
		if e = r.DeleteExternal(id); e != nil {
			return e
		}
		return s.revokeAll(r, g.UserID)
	})
	if err == nil {
		s.event(ctx, "provider_unlinked", p.UserID, "", "")
	}
	return err
}
