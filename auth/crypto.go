package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"
	"net/mail"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Argon2id hashes passwords with configurable Argon2id resource costs.
type Argon2id struct {
	// MemoryKiB and Iterations set the memory in KiB and number of passes; zero selects defaults.
	MemoryKiB, Iterations uint32
	// Parallelism sets the lane count; zero selects the default.
	Parallelism uint8
}

// parameters fills omitted Argon2id parameters.
func (a Argon2id) parameters() (uint32, uint32, uint8) {
	if a.MemoryKiB == 0 {
		a.MemoryKiB = 19 * 1024
	}
	if a.Iterations == 0 {
		a.Iterations = 2
	}
	if a.Parallelism == 0 {
		a.Parallelism = 1
	}
	return a.MemoryKiB, a.Iterations, a.Parallelism
}

// Validate rejects unsupported Argon2id resource costs.
func (a Argon2id) Validate() error {
	m, t, p := a.parameters()
	if m < 19*1024 || m > 256*1024 || t < 2 || t > 10 || p < 1 || p > 8 {
		return fmt.Errorf("%w: Argon2 parameters", ErrInvalidInput)
	}
	return nil
}

// Hash returns a salted Argon2id password hash in PHC format.
func (a Argon2id) Hash(ctx context.Context, password string) (string, error) {
	if e := a.Validate(); e != nil {
		return "", e
	}
	if e := ctx.Err(); e != nil {
		return "", e
	}
	salt := make([]byte, 16)
	if _, e := rand.Read(salt); e != nil {
		return "", e
	}
	memory, iterations, parallel := a.parameters()
	hash := argon2.IDKey([]byte(password), salt, iterations, memory, parallel, 32)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", memory, iterations, parallel, base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(hash)), ctx.Err()
}

// Verify checks a password against a bounded, encoded Argon2id hash.
func (Argon2id) Verify(ctx context.Context, password, encoded string) (bool, error) {
	if e := ctx.Err(); e != nil {
		return false, e
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false, ErrInvalidCredentials
	}
	var memory, iterations uint32
	var parallel uint8
	if _, e := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &parallel); e != nil || memory < 8 || memory > 256*1024 || iterations < 1 || iterations > 10 || parallel < 1 || parallel > 8 {
		return false, ErrInvalidCredentials
	}
	if fmt.Sprintf("m=%d,t=%d,p=%d", memory, iterations, parallel) != parts[3] {
		return false, ErrInvalidCredentials
	}
	salt, e := base64.RawStdEncoding.DecodeString(parts[4])
	if e != nil || len(salt) < 8 || len(salt) > 64 {
		return false, ErrInvalidCredentials
	}
	want, e := base64.RawStdEncoding.DecodeString(parts[5])
	if e != nil || len(want) != 32 {
		return false, ErrInvalidCredentials
	}
	got := argon2.IDKey([]byte(password), salt, iterations, memory, parallel, 32)
	return subtle.ConstantTimeCompare(got, want) == 1, ctx.Err()
}

// NeedsRehash reports whether a stored hash differs from the configured parameters.
func (a Argon2id) NeedsRehash(v string) bool {
	parts := strings.Split(v, "$")
	if len(parts) != 6 {
		return true
	}
	var memory, iterations uint32
	var parallel uint8
	if _, e := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &parallel); e != nil {
		return true
	}
	m, t, p := a.parameters()
	return memory < m || iterations < t || parallel < p
}

// validPassword checks the supported password length.
func validPassword(p string) bool {
	return utf8.ValidString(p) && utf8.RuneCountInString(p) >= 15 && utf8.RuneCountInString(p) <= 128 && len(p) <= 512
}

// Normalize canonicalizes an email address or E.164 phone number.
func Normalize(kind IdentifierKind, value string) (string, error) {
	value = strings.TrimSpace(value)
	switch kind {
	case Email:
		if len(value) > 254 || !utf8.ValidString(value) {
			return "", ErrInvalidInput
		}
		a, e := mail.ParseAddress(value)
		if e != nil || a.Address != value || strings.ContainsAny(value, "\r\n") {
			return "", ErrInvalidInput
		}
		return strings.ToLower(value), nil
	case Phone:
		if len(value) < 9 || len(value) > 16 || value[0] != '+' || value[1] == '0' {
			return "", ErrInvalidInput
		}
		for _, c := range value[1:] {
			if c < '0' || c > '9' {
				return "", ErrInvalidInput
			}
		}
		return value, nil
	default:
		return "", ErrInvalidInput
	}
}

// randomToken generates an unpredictable opaque credential.
func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, e := rand.Read(b); e != nil {
		return "", e
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// randomCode generates a cryptographically random verification code.
func randomCode() (string, error) {
	n, e := rand.Int(rand.Reader, big.NewInt(1000000))
	if e != nil {
		return "", e
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// digest returns the SHA-256 digest used for credential lookup.
func digest(v string) string { sum := sha256.Sum256([]byte(v)); return hex.EncodeToString(sum[:]) }

// identifierID derives a stable key from an identifier kind and normalized value.
func identifierID(kind IdentifierKind, value string) string {
	return digest(string(kind) + ":" + value)
}

// externalID derives a key from the provider, issuer, and subject tuple.
func externalID(provider, issuer, subject string) string {
	return digest(provider + "\x00" + issuer + "\x00" + subject)
}

// proof authenticates a challenge value using the active key.
func (s *Service) proof(value string) string {
	mac := hmac.New(sha256.New, s.options.Keys[s.options.ActiveKey])
	mac.Write([]byte(value))
	return s.options.ActiveKey + ":" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// verifyProof checks a challenge proof against the configured key ring.
func (s *Service) verifyProof(value, proof string) bool {
	id, encoded, ok := strings.Cut(proof, ":")
	if !ok {
		return false
	}
	key, ok := s.options.Keys[id]
	if !ok {
		return false
	}
	want, e := base64.RawURLEncoding.DecodeString(encoded)
	if e != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(value))
	return hmac.Equal(want, mac.Sum(nil))
}

// encrypt encrypts confidential flow state with purpose binding.
func (s *Service) encrypt(value, purpose string) (string, error) {
	block, e := aes.NewCipher(s.options.Keys[s.options.ActiveKey])
	if e != nil {
		return "", e
	}
	gcm, e := cipher.NewGCM(block)
	if e != nil {
		return "", e
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return "", e
	}
	sealed := gcm.Seal(nonce, nonce, []byte(value), []byte(purpose))
	return s.options.ActiveKey + "." + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// decrypt decrypts flow state only under the matching purpose.
func (s *Service) decrypt(value, purpose string) (string, error) {
	id, encoded, ok := strings.Cut(value, ".")
	if !ok {
		return "", ErrUnavailable
	}
	key, ok := s.options.Keys[id]
	if !ok {
		return "", ErrUnavailable
	}
	b, e := base64.RawURLEncoding.DecodeString(encoded)
	if e != nil {
		return "", ErrUnavailable
	}
	block, e := aes.NewCipher(key)
	if e != nil {
		return "", e
	}
	gcm, e := cipher.NewGCM(block)
	if e != nil {
		return "", e
	}
	if len(b) < gcm.NonceSize() {
		return "", ErrUnavailable
	}
	plain, e := gcm.Open(nil, b[:gcm.NonceSize()], b[gcm.NonceSize():], []byte(purpose))
	if e != nil {
		return "", ErrUnavailable
	}
	return string(plain), nil
}

// fixedWindow identifies the minute containing a millisecond timestamp.
func fixedWindow(now int64) string { return strconv.FormatInt(now/60000, 10) }
