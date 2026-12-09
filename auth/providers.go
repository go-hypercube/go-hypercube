package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"
)

// AuthorizationRequest contains the bindings for a provider authorization redirect.
type AuthorizationRequest struct {
	// State identifies the flow; Nonce binds the ID token; Verifier supplies PKCE; RedirectURI selects the callback.
	State, Nonce, Verifier, RedirectURI string
	// Reauthenticate requests a fresh authentication prompt.
	Reauthenticate bool
}
type (
	// ExternalProof contains provider credentials and the expected exchange bindings.
	ExternalProof struct {
		// Code or IDToken supplies proof; ClientID, Nonce, Verifier, and RedirectURI constrain validation.
		Code, IDToken, ClientID, Nonce, Verifier, RedirectURI string
	}
	// ExternalIdentity identifies a cryptographically verified provider account.
	ExternalIdentity struct {
		// Issuer and Subject uniquely identify the verified account.
		Issuer, Subject string
	}
)

// ExternalProvider must return identities only after cryptographic proof
// verification. Configure instances before registration; do not mutate them.
type ExternalProvider interface {
	// Validate checks adapter configuration before registration.
	Validate() error
	// AuthorizationURL creates a provider redirect bound to the request.
	AuthorizationURL(context.Context, AuthorizationRequest) (string, error)
	// Exchange exchanges an authorization code and verifies the resulting identity.
	Exchange(context.Context, ExternalProof) (ExternalIdentity, error)
	// VerifyNative verifies identity proof for an allowed native client.
	VerifyNative(context.Context, ExternalProof) (ExternalIdentity, error)
}

// OIDC implements OpenID Connect, including Google and Apple adapters.
type OIDC struct {
	// Issuer identifies discovery metadata; ClientID and ClientSecret configure browser exchanges.
	Issuer, ClientID, ClientSecret string
	// NativeClientIDs lists allowed native application audiences.
	NativeClientIDs []string
	// Scopes overrides the requested OIDC scopes.
	Scopes []string
	// HTTPClient optionally supplies provider HTTP settings. Non-positive timeouts
	// use a 10-second default without mutating the supplied client.
	HTTPClient *http.Client
	// AllowLoopbackHTTP permits local protocol test servers only.
	AllowLoopbackHTTP bool
	// mu serializes discovery initialization.
	mu sync.Mutex
	// discovered caches validated provider metadata.
	discovered *oidc.Provider
	// apple retains Apple client configuration when that adapter is selected.
	apple *AppleOptions
	// appleKey signs short-lived Apple client secrets.
	appleKey *ecdsa.PrivateKey
}

// Google configures Google's OIDC adapter with explicit native audiences.
func Google(clientID, clientSecret string, nativeClientIDs ...string) *OIDC {
	return &OIDC{Issuer: "https://accounts.google.com", ClientID: clientID, ClientSecret: clientSecret, NativeClientIDs: append([]string(nil), nativeClientIDs...)}
}

// AppleOptions configures Sign in with Apple credentials and audiences.
type AppleOptions struct {
	// ClientID identifies the service; TeamID and KeyID identify its signing key.
	ClientID, TeamID, KeyID string
	// PrivateKey contains a PEM-encoded PKCS#8 P-256 private key.
	PrivateKey []byte
	// NativeClientIDs lists allowed native application identifiers.
	NativeClientIDs []string
}

// Apple constructs the Apple adapter after validating its signing key.
func Apple(options AppleOptions) (*OIDC, error) {
	block, _ := pem.Decode(options.PrivateKey)
	if block == nil {
		return nil, fmt.Errorf("apple: invalid PEM private key")
	}
	parsed, e := x509.ParsePKCS8PrivateKey(block.Bytes)
	if e != nil {
		return nil, fmt.Errorf("apple key: %w", e)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve.Params().BitSize != 256 {
		return nil, fmt.Errorf("apple: P-256 key required")
	}
	p := &OIDC{Issuer: "https://appleid.apple.com", ClientID: options.ClientID, NativeClientIDs: append([]string(nil), options.NativeClientIDs...), apple: &options, appleKey: key}
	return p, p.Validate()
}

// Validate checks required client credentials and endpoint policy.
func (p *OIDC) Validate() error {
	if p.ClientID == "" {
		return fmt.Errorf("%w: OIDC client ID required", ErrInvalidInput)
	}
	if !p.allowedEndpoint(p.Issuer) {
		return fmt.Errorf("%w: OIDC HTTPS issuer required", ErrInvalidInput)
	}
	if p.apple != nil && (p.apple.TeamID == "" || p.apple.KeyID == "" || p.appleKey == nil) {
		return fmt.Errorf("%w: Apple team, key ID and private key required", ErrInvalidInput)
	}
	return nil
}

// allowedEndpoint checks the adapter's configured transport policy.
func (p *OIDC) allowedEndpoint(value string) bool {
	u, e := url.Parse(value)
	if e != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || p.AllowLoopbackHTTP && u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")
}

// httpContext attaches the configured HTTP client to provider calls.
func (p *OIDC) httpContext(ctx context.Context) context.Context {
	client := p.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	} else if client.Timeout <= 0 {
		// OIDC key refreshes run independently of the caller's context.
		bounded := *client
		bounded.Timeout = 10 * time.Second
		client = &bounded
	}
	return oidc.ClientContext(ctx, client)
}

// provider discovers and caches validated OIDC metadata.
func (p *OIDC) provider(ctx context.Context) (*oidc.Provider, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.discovered != nil {
		return p.discovered, nil
	}
	provider, e := oidc.NewProvider(p.httpContext(ctx), p.Issuer)
	if e != nil {
		return nil, fmt.Errorf("discover OIDC provider: %w", e)
	}
	var metadata struct {
		JWKS string `json:"jwks_uri"`
	}
	if e = provider.Claims(&metadata); e != nil {
		return nil, e
	}
	endpoint := provider.Endpoint()
	if !p.allowedEndpoint(endpoint.AuthURL) || !p.allowedEndpoint(endpoint.TokenURL) || !p.allowedEndpoint(metadata.JWKS) {
		return nil, fmt.Errorf("OIDC discovery returned unsafe endpoints")
	}
	p.discovered = provider
	return provider, nil
}

// secret returns the configured client secret or signs an Apple client assertion.
func (p *OIDC) secret(clientID string) (string, error) {
	if p.apple == nil {
		return p.ClientSecret, nil
	}
	signer, e := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: p.appleKey}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", p.apple.KeyID))
	if e != nil {
		return "", e
	}
	now := time.Now()
	return jwt.Signed(signer).Claims(jwt.Claims{Issuer: p.apple.TeamID, Subject: clientID, Audience: jwt.Audience{"https://appleid.apple.com"}, IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(5 * time.Minute))}).Serialize()
}

// config builds OAuth settings for the selected audience and redirect.
func (p *OIDC) config(ctx context.Context, clientID, redirect string) (oauth2.Config, error) {
	provider, e := p.provider(ctx)
	if e != nil {
		return oauth2.Config{}, e
	}
	secret, e := p.secret(clientID)
	if e != nil {
		return oauth2.Config{}, e
	}
	scopes := []string{oidc.ScopeOpenID}
	for _, scope := range p.Scopes {
		if scope != oidc.ScopeOpenID {
			scopes = append(scopes, scope)
		}
	}
	endpoint := provider.Endpoint()
	if p.apple != nil {
		endpoint.AuthStyle = oauth2.AuthStyleInParams
		scopes = []string{"openid", "email", "name"}
	}
	return oauth2.Config{ClientID: clientID, ClientSecret: secret, RedirectURL: redirect, Endpoint: endpoint, Scopes: scopes}, nil
}

// AuthorizationURL creates a state, nonce, and PKCE-bound provider redirect.
func (p *OIDC) AuthorizationURL(ctx context.Context, request AuthorizationRequest) (string, error) {
	c, e := p.config(ctx, p.ClientID, request.RedirectURI)
	if e != nil {
		return "", e
	}
	params := []oauth2.AuthCodeOption{oidc.Nonce(request.Nonce)}
	if p.apple == nil {
		params = append(params, oauth2.S256ChallengeOption(request.Verifier))
	} else {
		params = append(params, oauth2.SetAuthURLParam("response_mode", "form_post"))
	}
	if request.Reauthenticate {
		params = append(params, oauth2.SetAuthURLParam("prompt", "login"), oauth2.SetAuthURLParam("max_age", "0"))
	}
	return c.AuthCodeURL(request.State, params...), nil
}

// verify verifies an ID token's issuer, audience, nonce, and identity claims.
func (p *OIDC) verify(ctx context.Context, raw, clientID, nonce string) (ExternalIdentity, error) {
	if raw == "" || len(raw) > 16384 || nonce == "" {
		return ExternalIdentity{}, ErrInvalidCredentials
	}
	provider, e := p.provider(ctx)
	if e != nil {
		return ExternalIdentity{}, e
	}
	token, e := provider.Verifier(&oidc.Config{ClientID: clientID}).Verify(p.httpContext(ctx), raw)
	if e != nil {
		return ExternalIdentity{}, ErrInvalidCredentials
	}
	if token.Nonce != nonce || token.Subject == "" || len(token.Subject) > 512 || token.IssuedAt.After(time.Now().Add(time.Minute)) {
		return ExternalIdentity{}, ErrInvalidCredentials
	}
	var claims struct {
		AuthorizedParty string `json:"azp"`
	}
	if e = token.Claims(&claims); e != nil {
		return ExternalIdentity{}, ErrInvalidCredentials
	}
	if len(token.Audience) > 1 && claims.AuthorizedParty == "" || claims.AuthorizedParty != "" && claims.AuthorizedParty != clientID && !slices.Contains(p.NativeClientIDs, claims.AuthorizedParty) {
		return ExternalIdentity{}, ErrInvalidCredentials
	}
	// The verifier accepts Google's documented issuer aliases. Use the configured
	// issuer consistently so web and native tokens resolve to the same account.
	return ExternalIdentity{p.Issuer, token.Subject}, nil
}

// Exchange exchanges an authorization code and verifies the returned ID token.
func (p *OIDC) Exchange(ctx context.Context, proof ExternalProof) (ExternalIdentity, error) {
	if proof.Code == "" || len(proof.Code) > 4096 {
		return ExternalIdentity{}, ErrInvalidCredentials
	}
	clientID := p.ClientID
	if proof.ClientID != "" {
		if !slices.Contains(p.NativeClientIDs, proof.ClientID) {
			return ExternalIdentity{}, ErrInvalidCredentials
		}
		clientID = proof.ClientID
	}
	c, e := p.config(ctx, clientID, proof.RedirectURI)
	if e != nil {
		return ExternalIdentity{}, e
	}
	var options []oauth2.AuthCodeOption
	if p.apple == nil {
		options = append(options, oauth2.VerifierOption(proof.Verifier))
	}
	token, e := c.Exchange(p.httpContext(ctx), proof.Code, options...)
	if e != nil {
		var response *oauth2.RetrieveError
		if errors.As(e, &response) {
			return ExternalIdentity{}, ErrInvalidCredentials
		}
		return ExternalIdentity{}, fmt.Errorf("OIDC exchange: %w", e)
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return ExternalIdentity{}, ErrInvalidCredentials
	}
	return p.verify(ctx, raw, clientID, proof.Nonce)
}

// VerifyNative verifies proof only for an explicitly allowed native client.
func (p *OIDC) VerifyNative(ctx context.Context, proof ExternalProof) (ExternalIdentity, error) {
	if !slices.Contains(p.NativeClientIDs, proof.ClientID) {
		return ExternalIdentity{}, ErrInvalidCredentials
	}
	nonce := proof.Nonce
	if p.apple != nil {
		nonce = digest(nonce)
	}
	identity, e := p.verify(ctx, proof.IDToken, proof.ClientID, nonce)
	if e != nil {
		return ExternalIdentity{}, e
	}
	if p.apple != nil {
		proof.Nonce = nonce
		other, e := p.Exchange(ctx, proof)
		if e != nil {
			return ExternalIdentity{}, e
		}
		if other != identity {
			return ExternalIdentity{}, ErrInvalidCredentials
		}
	}
	return identity, nil
}

// validIdentity checks that a verified external identity has usable identifiers.
func validIdentity(i ExternalIdentity) bool {
	return i.Issuer != "" && i.Subject != "" && len(i.Issuer) <= 2048 && len(i.Subject) <= 512 && !strings.ContainsRune(i.Subject, 0)
}
