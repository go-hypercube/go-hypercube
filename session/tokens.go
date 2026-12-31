package session

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/appkey"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// TokenStrategy issues and validates credentials. Implementations must be safe
// for concurrent use and generate unpredictable, unique bearer credentials.
type TokenStrategy interface {
	// Generate returns a new credential valid until expiry.
	Generate(ctx context.Context, expiry time.Time) (string, error)
	// Validate checks credential format and any cryptographic claims.
	Validate(ctx context.Context, token string) error
}

// RandomTokens generates 256-bit opaque credentials using crypto/rand.
type RandomTokens struct{}

// Generate returns a URL-safe random token. Expiry is enforced by storage.
func (RandomTokens) Generate(ctx context.Context, _ time.Time) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Validate checks the canonical random token encoding; storage proves existence.
func (RandomTokens) Validate(ctx context.Context, token string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) != 32 || base64.RawURLEncoding.EncodeToString(b) != token {
		return ErrInvalidToken
	}
	return nil
}

// JWTTokens issues HS256 session credentials containing no application data.
type JWTTokens struct {
	// secret is a private copy of the signing key.
	secret []byte
	// keys holds optional rotating purpose keys.
	keys appkey.Set
	// issuer and audience constrain where tokens may be used.
	issuer, audience string
}

// NewJWTTokens requires a separate random key of at least 32 bytes and explicit
// issuer/audience values. Signing uses the existing go-jose dependency.
func NewJWTTokens(secret []byte, issuer, audience string) (*JWTTokens, error) {
	if len(secret) < 32 || issuer == "" || audience == "" {
		return nil, fmt.Errorf("%w: JWT key, issuer and audience required", ErrInvalidOptions)
	}
	return &JWTTokens{secret: append([]byte(nil), secret...), issuer: issuer, audience: audience}, nil
}

// Generate signs a unique credential with an absolute expiry.
func (j *JWTTokens) Generate(ctx context.Context, expiry time.Time) (string, error) {
	id, err := (RandomTokens{}).Generate(ctx, expiry)
	if err != nil {
		return "", err
	}
	secret := j.secret
	if j.keys.Valid() {
		secret, _ = j.keys.Key(j.keys.ActiveID())
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: secret}, (&jose.SignerOptions{}).WithType("hypercube-session+jwt").WithHeader("kid", j.keys.ActiveID()))
	if err != nil {
		return "", err
	}
	return jwt.Signed(signer).Claims(jwt.Claims{ID: id, Issuer: j.issuer, Audience: jwt.Audience{j.audience}, IssuedAt: jwt.NewNumericDate(time.Now()), Expiry: jwt.NewNumericDate(expiry)}).Serialize()
}

// Validate verifies the signature and required claims without accepting other algorithms.
func (j *JWTTokens) Validate(ctx context.Context, token string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	parsed, err := jwt.ParseSigned(token, []jose.SignatureAlgorithm{jose.HS256})
	if err != nil {
		return ErrInvalidToken
	}
	if len(parsed.Headers) != 1 || parsed.Headers[0].ExtraHeaders[jose.HeaderType] != "hypercube-session+jwt" {
		return ErrInvalidToken
	}
	var claims jwt.Claims
	secret := j.secret
	if j.keys.Valid() {
		var ok bool
		secret, ok = j.keys.Key(parsed.Headers[0].KeyID)
		if !ok {
			return ErrInvalidToken
		}
	}
	if err = parsed.Claims(secret, &claims); err != nil {
		return ErrInvalidToken
	}
	if claims.ID == "" || claims.Expiry == nil || claims.IssuedAt == nil {
		return ErrInvalidToken
	}
	if err = claims.ValidateWithLeeway(jwt.Expected{Issuer: j.issuer, AnyAudience: jwt.Audience{j.audience}, Time: time.Now()}, 0); err != nil {
		return ErrInvalidToken
	}
	return nil
}

// NewJWTKeyTokens constructs JWTs with active-key signing and identified retained-key verification.
func NewJWTKeyTokens(keys appkey.Set, issuer, audience string) (*JWTTokens, error) {
	if !keys.Valid() || issuer == "" || audience == "" {
		return nil, ErrInvalidOptions
	}
	return &JWTTokens{keys: keys, issuer: issuer, audience: audience}, nil
}
