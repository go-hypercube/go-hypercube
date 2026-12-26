// Package payload protects job payloads with immutable, configured AES-256-GCM
// keys. Keys must persist across application restarts. Routing metadata, key IDs,
// sizes, timing, attempts, and Extra remain visible; encryption prevents neither
// replay nor duplicate execution. Handlers remain responsible for idempotency.
package payload

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"

	"github.com/go-hypercube/go-hypercube/config"
)

// Public failure categories contain no supplied values or plaintext.
var (
	ErrInvalidOptions      = errors.New("invalid job payload encryption options")
	ErrUnavailable         = errors.New("job payload encryption unavailable")
	ErrInvalidMetadata     = errors.New("invalid job payload metadata")
	ErrEncryptionRequired  = errors.New("job payload encryption required")
	ErrUnsupportedEncoding = errors.New("unsupported job payload encoding")
	ErrInvalidEnvelope     = errors.New("invalid job payload envelope")
	ErrUnsupportedEnvelope = errors.New("unsupported job payload envelope")
	ErrUnknownKey          = errors.New("unknown job payload key")
	ErrAuthentication      = errors.New("job payload authentication failed")
)

// keyIDPattern defines the protocol's ASCII identifier syntax.
var keyIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Options selects a persistent keyring and application policy.
type Options struct {
	// RequireAll requires encryption for every registered job.
	RequireAll bool
	// ActiveKeyID selects the key for new encryption.
	ActiveKeyID string
	// Keys maps IDs to exactly 32 bytes of persistent key material.
	Keys map[string][]byte
}

// Metadata binds ciphertext to its logical routing identity.
type Metadata struct {
	// MessageID is the logical message ID.
	MessageID string
	// QueueName is the destination queue.
	QueueName string
	// Namespace is the registration namespace and may be empty.
	Namespace string
	// JobName is the registered handler name.
	JobName string
}

// Protector holds privately copied immutable keys and is safe for concurrent use.
// It owns no goroutines and requires no shutdown.
type Protector struct {
	// options is private and never modified after construction.
	options Options
}

// New validates and privately copies a keyring. Empty options explicitly disable encryption.
func New(options Options) (*Protector, error) {
	if len(options.Keys) == 0 {
		if options.Keys != nil || options.ActiveKeyID != "" || options.RequireAll {
			return nil, ErrInvalidOptions
		}
		return &Protector{}, nil
	}
	if !keyIDPattern.MatchString(options.ActiveKeyID) {
		return nil, ErrInvalidOptions
	}
	copied := make(map[string][]byte, len(options.Keys))
	for id, key := range options.Keys {
		if !keyIDPattern.MatchString(id) || len(key) != 32 {
			return nil, ErrInvalidOptions
		}
		copied[id] = bytes.Clone(key)
	}
	if _, ok := copied[options.ActiveKeyID]; !ok {
		return nil, ErrInvalidOptions
	}
	options.Keys = copied
	return &Protector{options: options}, nil
}

// FromConfig reads only JOB_PAYLOAD_REQUIRE_ALL, JOB_PAYLOAD_ACTIVE_KEY_ID,
// and JOB_PAYLOAD_KEYS. Diagnostics never include supplied values.
func FromConfig(c config.Config) (*Protector, error) {
	var op Options
	if c == nil {
		return New(op)
	}
	if s, ok := c.Lookup("JOB_PAYLOAD_REQUIRE_ALL"); ok {
		v, err := strconv.ParseBool(s)
		if err != nil {
			return nil, fmt.Errorf("JOB_PAYLOAD_REQUIRE_ALL: %w", ErrInvalidOptions)
		}
		op.RequireAll = v
	}
	active, hasActive := c.Lookup("JOB_PAYLOAD_ACTIVE_KEY_ID")
	raw, hasKeys := c.Lookup("JOB_PAYLOAD_KEYS")
	if hasActive != hasKeys || (hasActive && active == "") {
		return nil, fmt.Errorf("JOB_PAYLOAD_ACTIVE_KEY_ID/JOB_PAYLOAD_KEYS: %w", ErrInvalidOptions)
	}
	op.ActiveKeyID = active
	if hasKeys {
		keys, err := parseKeys(raw)
		if err != nil {
			return nil, fmt.Errorf("JOB_PAYLOAD_KEYS: %w", ErrInvalidOptions)
		}
		op.Keys = keys
	}
	return New(op)
}

// parseKeys rejects duplicate IDs and trailing JSON without exposing input.
func parseKeys(raw string) (map[string][]byte, error) {
	d := json.NewDecoder(bytes.NewBufferString(raw))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, ErrInvalidOptions
	}
	keys := map[string][]byte{}
	for d.More() {
		t, err = d.Token()
		if err != nil {
			return nil, ErrInvalidOptions
		}
		id, ok := t.(string)
		if !ok {
			return nil, ErrInvalidOptions
		}
		if _, ok := keys[id]; ok {
			return nil, ErrInvalidOptions
		}
		var value string
		if d.Decode(&value) != nil {
			return nil, ErrInvalidOptions
		}
		key, err := base64.StdEncoding.Strict().DecodeString(value)
		if err != nil || base64.StdEncoding.EncodeToString(key) != value {
			return nil, ErrInvalidOptions
		}
		keys[id] = key
	}
	if _, err = d.Token(); err != nil {
		return nil, ErrInvalidOptions
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, ErrInvalidOptions
	}
	return keys, nil
}

// Enabled reports whether new payloads can be sealed. A nil protector is disabled.
func (p *Protector) Enabled() bool { return p != nil && len(p.options.Keys) > 0 }

// RequireAll reports application-wide enforcement.
func (p *Protector) RequireAll() bool { return p != nil && p.options.RequireAll }

// validMetadata checks required identity fields.
func validMetadata(m Metadata) bool { return m.MessageID != "" && m.QueueName != "" && m.JobName != "" }

// aad implements the version-one associated-data construction.
func aad(header []byte, m Metadata) []byte {
	b := append([]byte("hypercube.job-payload\x00"), byte(1))
	b = append(b, header...)
	for _, s := range []string{m.MessageID, m.QueueName, m.Namespace, m.JobName} {
		b = binary.BigEndian.AppendUint64(b, uint64(len(s)))
		b = append(b, s...)
	}
	return b
}

// aead constructs independent standard-library cipher state per operation.
func aead(key []byte) cipher.AEAD {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic("invalid private payload key")
	}
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic("invalid payload cipher")
	}
	return gcm
}

// Seal returns an independently allocated envelope preserving nil versus empty.
// Rotate before 2^32 encryptions per key material across all producers.
func (p *Protector) Seal(ctx context.Context, m Metadata, plaintext []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !p.Enabled() {
		return nil, ErrUnavailable
	}
	if !validMetadata(m) {
		return nil, ErrInvalidMetadata
	}
	id := p.options.ActiveKeyID
	header := append([]byte{'H', 'C', 'J', 'P', 1, 1, byte(len(id))}, id...)
	inner := make([]byte, 1, len(plaintext)+1)
	if plaintext != nil {
		inner[0] = 1
	}
	inner = append(inner, plaintext...)
	body := aead(p.options.Keys[id]).Seal(nil, nil, inner, aad(header, m))
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return append(header, body...), nil
}

// Open validates framing before key lookup and authenticates before returning any
// plaintext. It never retries another key or interprets failure as plaintext.
func (p *Protector) Open(ctx context.Context, m Metadata, envelope []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validMetadata(m) {
		return nil, ErrInvalidMetadata
	}
	if len(envelope) < 7 || string(envelope[:4]) != "HCJP" {
		return nil, ErrInvalidEnvelope
	}
	if envelope[4] != 1 || envelope[5] != 1 {
		return nil, ErrUnsupportedEnvelope
	}
	n := int(envelope[6])
	if n < 1 || n > 64 || len(envelope) < 7+n+29 {
		return nil, ErrInvalidEnvelope
	}
	id := string(envelope[7 : 7+n])
	if !keyIDPattern.MatchString(id) {
		return nil, ErrInvalidEnvelope
	}
	var key []byte
	if p != nil {
		key = p.options.Keys[id]
	}
	if key == nil {
		return nil, ErrUnknownKey
	}
	inner, err := aead(key).Open(nil, nil, envelope[7+n:], aad(envelope[:7+n], m))
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		return nil, ErrAuthentication
	}
	if len(inner) == 0 || inner[0] > 1 || (inner[0] == 0 && len(inner) != 1) {
		return nil, ErrInvalidEnvelope
	}
	if inner[0] == 0 {
		return nil, nil
	}
	result := make([]byte, len(inner)-1)
	copy(result, inner[1:])
	return result, nil
}
