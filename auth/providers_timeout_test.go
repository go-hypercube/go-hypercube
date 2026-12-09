package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// oidcTimeoutTransport simulates provider responses without network I/O.
type oidcTimeoutTransport func(*http.Request) (*http.Response, error)

// RoundTrip executes the simulated provider request.
func (f oidcTimeoutTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestOIDCJWKSFetchTimeout checks that stalled key fetches expire and later logins recover.
func TestOIDCJWKSFetchTimeout(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "timeout-key"))
	must(t, err)
	keys, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "timeout-key", Algorithm: "RS256", Use: "sig"}}})
	must(t, err)

	for _, test := range []struct {
		// name identifies the timeout policy; timeout is configured and want is enforced.
		name          string
		timeout, want time.Duration
	}{
		{"unset", 0, 10 * time.Second},
		{"negative", -time.Second, 10 * time.Second},
		{"configured", 3 * time.Second, 3 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				abort := make(chan struct{})
				defer close(abort)
				var fetches atomic.Int32
				client := &http.Client{Timeout: test.timeout, Transport: oidcTimeoutTransport(func(r *http.Request) (*http.Response, error) {
					var body string
					switch r.URL.Path {
					case "/.well-known/openid-configuration":
						body = `{"issuer":"https://issuer.example","authorization_endpoint":"https://issuer.example/authorize","token_endpoint":"https://issuer.example/token","jwks_uri":"https://issuer.example/keys","id_token_signing_alg_values_supported":["RS256"]}`
					case "/keys":
						if fetches.Add(1) == 1 {
							select {
							case <-r.Context().Done():
								return nil, r.Context().Err()
							case <-abort:
								return nil, context.Canceled
							}
						}
						body = string(keys)
					default:
						return nil, fmt.Errorf("unexpected provider endpoint: %s", r.URL.Path)
					}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				})}
				provider := &OIDC{Issuer: "https://issuer.example", ClientID: "web-client", NativeClientIDs: []string{"native-client"}, HTTPClient: client}
				raw, err := jwt.Signed(signer).Claims(jwt.Claims{Issuer: provider.Issuer, Subject: "subject", Audience: jwt.Audience{"native-client"}, IssuedAt: jwt.NewNumericDate(time.Now()), Expiry: jwt.NewNumericDate(time.Now().Add(time.Hour))}).Claims(map[string]any{"nonce": "nonce"}).Serialize()
				must(t, err)
				proof := ExternalProof{ClientID: "native-client", IDToken: raw, Nonce: "nonce"}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()

				start := time.Now()
				_, err = provider.VerifyNative(ctx, proof)
				checkError(t, err, ErrInvalidCredentials)
				if elapsed := time.Since(start); elapsed != test.want {
					t.Fatalf("stalled key fetch returned after %s, want %s", elapsed, test.want)
				}
				if client.Timeout != test.timeout {
					t.Fatalf("caller client timeout changed to %s, want %s", client.Timeout, test.timeout)
				}
				// Let the shared key refresh finish before starting the next login.
				synctest.Wait()
				identity, err := provider.VerifyNative(ctx, proof)
				must(t, err)
				if identity.Subject != "subject" {
					t.Fatalf("recovered login returned subject %q", identity.Subject)
				}
			})
		})
	}
}
