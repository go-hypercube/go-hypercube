package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

type protocolServer struct {
	server  *httptest.Server
	signer  jose.Signer
	mu      sync.Mutex
	codes   map[string]struct{ token, challenge string }
	secrets chan string
}

func newProtocolServer(t *testing.T) *protocolServer {
	t.Helper()
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	must(t, e)
	signer, e := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "test-key"))
	must(t, e)
	p := &protocolServer{signer: signer, codes: map[string]struct{ token, challenge string }{}, secrets: make(chan string, 16)}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": p.server.URL, "authorization_endpoint": p.server.URL + "/authorize", "token_endpoint": p.server.URL + "/token", "jwks_uri": p.server.URL + "/keys", "response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"RS256"}, "code_challenge_methods_supported": []string{"S256"}})
		case "/keys":
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "test-key", Algorithm: "RS256", Use: "sig"}}})
		case "/token":
			if e := r.ParseForm(); e != nil {
				t.Error(e)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if secret := r.PostForm.Get("client_secret"); secret != "" {
				p.secrets <- secret
			}
			p.mu.Lock()
			code, ok := p.codes[r.Form.Get("code")]
			if ok {
				delete(p.codes, r.Form.Get("code"))
			}
			p.mu.Unlock()
			if !ok || code.challenge != "" && pkce(r.Form.Get("code_verifier")) != code.challenge {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "provider-access", "token_type": "Bearer", "id_token": code.token, "expires_in": 3600})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(p.server.Close)
	return p
}

func TestAppleNativeNonceCodeExchangeAndClientSecret(t *testing.T) {
	server := newProtocolServer(t)
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, e)
	encoded, e := x509.MarshalPKCS8PrivateKey(key)
	must(t, e)
	provider, e := Apple(AppleOptions{ClientID: "web-client", TeamID: "team-id", KeyID: "apple-key", PrivateKey: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), NativeClientIDs: []string{"native-client"}})
	must(t, e)
	provider.Issuer = server.server.URL
	provider.AllowLoopbackHTTP = true
	authorize, e := provider.AuthorizationURL(t.Context(), AuthorizationRequest{State: "state", Nonce: "nonce", Verifier: strings.Repeat("v", 43), RedirectURI: "https://app.example/callback"})
	must(t, e)
	u, e := url.Parse(authorize)
	must(t, e)
	if u.Query().Get("response_mode") != "form_post" {
		t.Fatal("Apple POST mode missing")
	}
	nonce := "native-raw-nonce"
	token := server.token(t, server.server.URL, "native-client", "apple-subject", digest(nonce), time.Now().Add(time.Hour))
	code := server.code(t, "native-client", "apple-subject", digest(nonce), "")
	identity, e := provider.VerifyNative(t.Context(), ExternalProof{ClientID: "native-client", Nonce: nonce, Code: code, IDToken: token})
	must(t, e)
	if identity.Subject != "apple-subject" {
		t.Fatal("wrong Apple identity")
	}
	signed, e := jwt.ParseSigned(<-server.secrets, []jose.SignatureAlgorithm{jose.ES256})
	must(t, e)
	var claims jwt.Claims
	must(t, signed.Claims(&key.PublicKey, &claims))
	if claims.Issuer != "team-id" || claims.Subject != "native-client" || !claims.Audience.Contains("https://appleid.apple.com") {
		t.Fatalf("incorrect client-secret claims: %+v", claims)
	}
	if claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > 5*time.Minute {
		t.Fatal("client secret lives too long")
	}
	_, e = provider.VerifyNative(t.Context(), ExternalProof{ClientID: "native-client", Nonce: "wrong-nonce", IDToken: token, Code: code})
	checkError(t, e, ErrInvalidCredentials)
}

func (p *protocolServer) token(t *testing.T, issuer, audience, subject, nonce string, expiry time.Time) string {
	t.Helper()
	raw, e := jwt.Signed(p.signer).Claims(jwt.Claims{Issuer: issuer, Subject: subject, Audience: jwt.Audience{audience}, IssuedAt: jwt.NewNumericDate(time.Now()), Expiry: jwt.NewNumericDate(expiry)}).Claims(map[string]any{"nonce": nonce}).Serialize()
	must(t, e)
	return raw
}

func (p *protocolServer) code(t *testing.T, audience, subject, nonce, challenge string) string {
	t.Helper()
	code, e := randomToken()
	must(t, e)
	raw := p.token(t, p.server.URL, audience, subject, nonce, time.Now().Add(time.Hour))
	p.mu.Lock()
	p.codes[code] = struct{ token, challenge string }{raw, challenge}
	p.mu.Unlock()
	return code
}

func (p *protocolServer) provider() *OIDC {
	return &OIDC{Issuer: p.server.URL, ClientID: "web-client", ClientSecret: "test-secret", NativeClientIDs: []string{"native-client"}, AllowLoopbackHTTP: true}
}

func TestOIDCProofValidation(t *testing.T) {
	server := newProtocolServer(t)
	provider := server.provider()
	ctx := context.Background()
	valid := server.token(t, server.server.URL, "native-client", "subject", "nonce", time.Now().Add(time.Hour))
	identity, e := provider.VerifyNative(ctx, ExternalProof{IDToken: valid, ClientID: "native-client", Nonce: "nonce"})
	must(t, e)
	if identity.Subject != "subject" {
		t.Fatal("wrong identity")
	}
	cases := []struct{ name, token, client, nonce string }{
		{"audience", server.token(t, server.server.URL, "attacker-client", "subject", "nonce", time.Now().Add(time.Hour)), "native-client", "nonce"},
		{"nonce", valid, "native-client", "different"},
		{"issuer", server.token(t, "https://attacker.example", "native-client", "subject", "nonce", time.Now().Add(time.Hour)), "native-client", "nonce"},
		{"expired", server.token(t, server.server.URL, "native-client", "subject", "nonce", time.Now().Add(-time.Hour)), "native-client", "nonce"},
		{"client_allowlist", valid, "unregistered-client", "nonce"},
		{"signature", valid[:len(valid)-8] + "aaaaaaaa", "native-client", "nonce"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, e := provider.VerifyNative(ctx, ExternalProof{IDToken: tc.token, ClientID: tc.client, Nonce: tc.nonce})
			checkError(t, e, ErrInvalidCredentials)
		})
	}
}

func TestOAuthBrowserBindingLinkingAndReplay(t *testing.T) {
	server := newProtocolServer(t)
	f := newFixture(t, func(o *Options) { o.BaseURL = "https://app.example"; o.Providers["google"] = server.provider() })
	binding := strings.Repeat("b", 32)
	start, e := f.s.BeginOAuth(f.ctx, "google", OAuthOptions{Login: LoginOptions{Guard: SessionGuard, IP: "ip"}, BrowserBinding: binding})
	must(t, e)
	u, e := url.Parse(start.URL)
	must(t, e)
	query := u.Query()
	if query.Get("code_challenge_method") != "S256" {
		t.Fatal("missing PKCE")
	}
	code := server.code(t, "web-client", "external-subject", query.Get("nonce"), query.Get("code_challenge"))
	redirect, e := f.s.CaptureOAuth(f.ctx, "google", query.Get("state"), code)
	must(t, e)
	if !strings.HasPrefix(redirect, "/auth/oauth/complete?") {
		t.Fatalf("redirect %s", redirect)
	}
	_, e = f.s.CompleteOAuth(f.ctx, query.Get("state"), "attacker", "")
	checkError(t, e, ErrInvalidChallenge)
	result, e := f.s.CompleteOAuth(f.ctx, query.Get("state"), binding, "")
	must(t, e)
	_, e = f.s.CompleteOAuth(f.ctx, query.Get("state"), binding, "")
	checkError(t, e, ErrInvalidChallenge)
	accounts, e := f.s.ExternalAccounts(f.ctx, *result.Principal)
	must(t, e)
	checkError(t, f.s.Unlink(f.ctx, *result.Principal, accounts[0].ID), ErrLastMethod)
	var count int
	must(t, f.db.QueryRow("SELECT COUNT(*) FROM auth_passwords").Scan(&count))
	if count != 0 {
		t.Fatal("OAuth created a password")
	}
	local := f.register(t, "local@example.com", SessionGuard)
	link, e := f.s.BeginOAuth(f.ctx, "google", OAuthOptions{Login: LoginOptions{Guard: SessionGuard, IP: "ip2"}, BrowserBinding: binding, LinkTo: local.Principal})
	must(t, e)
	linkURL, e := url.Parse(link.URL)
	must(t, e)
	q := linkURL.Query()
	code = server.code(t, "web-client", "external-subject", q.Get("nonce"), q.Get("code_challenge"))
	_, e = f.s.CaptureOAuth(f.ctx, "google", q.Get("state"), code)
	must(t, e)
	_, e = f.s.CompleteOAuth(f.ctx, q.Get("state"), binding, "")
	checkError(t, e, ErrConflict)
}

func TestNativeChallengeAndMobileReturn(t *testing.T) {
	server := newProtocolServer(t)
	f := newFixture(t, func(o *Options) {
		o.BaseURL = "https://app.example"
		o.Providers["google"] = server.provider()
		o.MobileRedirects = []string{"myapp://auth/return"}
	})
	native, e := f.s.BeginNative(f.ctx, "google", "native-client", "ip", nil)
	must(t, e)
	token := server.token(t, server.server.URL, "native-client", "native-subject", native.Nonce, time.Now().Add(time.Hour))
	result, e := f.s.CompleteNative(f.ctx, native.Challenge, token, "")
	must(t, e)
	if result.Tokens == nil {
		t.Fatal("native login did not issue API tokens")
	}
	_, e = f.s.CompleteNative(f.ctx, native.Challenge, token, "")
	checkError(t, e, ErrInvalidChallenge)
	verifier := strings.Repeat("v", 43)
	start, e := f.s.BeginOAuth(f.ctx, "google", OAuthOptions{Login: LoginOptions{Guard: BearerGuard, IP: "ip2"}, MobileRedirect: "myapp://auth/return", MobileChallenge: pkce(verifier)})
	must(t, e)
	u, e := url.Parse(start.URL)
	must(t, e)
	q := u.Query()
	code := server.code(t, "web-client", "native-subject", q.Get("nonce"), q.Get("code_challenge"))
	redirect, e := f.s.CaptureOAuth(f.ctx, "google", q.Get("state"), code)
	must(t, e)
	if strings.Contains(redirect, "access_token") || !strings.HasPrefix(redirect, "myapp://auth/return?code=") {
		t.Fatal("unsafe app handoff")
	}
	_, e = f.s.CompleteOAuth(f.ctx, q.Get("state"), "", strings.Repeat("w", 43))
	checkError(t, e, ErrInvalidChallenge)
	mobile, e := f.s.CompleteOAuth(f.ctx, q.Get("state"), "", verifier)
	must(t, e)
	if mobile.Principal.UserID != result.Principal.UserID {
		t.Fatal("browser and native identity split")
	}
}
