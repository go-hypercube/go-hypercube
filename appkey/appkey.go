// Package appkey derives independent purpose keys from persistent application masters.
package appkey

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// ErrInvalid identifies invalid key material or derivation purposes without secrets.
var (
	ErrInvalid = errors.New("invalid application keys")
	// purposePattern bounds the stable purpose namespace.
	purposePattern = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,127}$`)
)

// Ring owns immutable copies of a current master and up to eight retained masters.
type (
	Ring struct {
		// masters stores detached key material under stable master fingerprints.
		masters Set
	}
	// Set owns immutable purpose keys. Its zero value is disabled.
	Set struct {
		// active identifies the writer key.
		active string
		// ids preserves current then retained configuration order.
		ids []string
		// keys maps stable identifiers to detached material.
		keys map[string][]byte
	}
)

// New validates and copies masters; duplicate keys are rejected.
func New(current []byte, previous ...[]byte) (*Ring, error) {
	if len(previous) > 8 {
		return nil, ErrInvalid
	}
	s := Set{keys: map[string][]byte{}}
	for _, key := range append([][]byte{current}, previous...) {
		if len(key) != 32 {
			return nil, ErrInvalid
		}
		sum := sha256.Sum256(key)
		id := hex.EncodeToString(sum[:])
		if _, ok := s.keys[id]; ok {
			return nil, ErrInvalid
		}
		s.keys[id] = bytes.Clone(key)
		s.ids = append(s.ids, id)
	}
	s.active = s.ids[0]
	return &Ring{masters: s}, nil
}

// Derive returns detached 32-byte keys in a versioned HKDF-SHA256 purpose domain.
func (r *Ring) Derive(purpose string) (Set, error) {
	if r == nil || !r.masters.Valid() || !purposePattern.MatchString(purpose) {
		return Set{}, ErrInvalid
	}
	s := Set{active: r.masters.active, ids: append([]string(nil), r.masters.ids...), keys: map[string][]byte{}}
	for id, key := range r.masters.keys {
		derived, err := hkdf.Key(sha256.New, key, nil, "hypercube/appkey/v1/"+purpose, 32)
		if err != nil {
			return Set{}, ErrInvalid
		}
		s.keys[id] = derived
	}
	return s, nil
}

// ActiveID identifies the key used for new writes.
func (s Set) ActiveID() string { return s.active }

// Key returns a detached key or false for unknown IDs.
func (s Set) Key(id string) ([]byte, bool) { key, ok := s.keys[id]; return bytes.Clone(key), ok }

// IDs returns active then retained key IDs in configured order.
func (s Set) IDs() []string { return append([]string(nil), s.ids...) }

// Valid reports whether the set has an active key.
func (s Set) Valid() bool { return len(s.keys[s.active]) == 32 }

// Format prevents formatted diagnostics from exposing master material.
func (r *Ring) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[redacted application keys]") }

// Format prevents formatted diagnostics from exposing derived material.
func (s Set) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[redacted purpose keys]") }

// MarshalJSON redacts master material during serialization.
func (r *Ring) MarshalJSON() ([]byte, error) { return []byte(`"[redacted application keys]"`), nil }

// MarshalJSON redacts purpose material during serialization.
func (s Set) MarshalJSON() ([]byte, error) { return []byte(`"[redacted purpose keys]"`), nil }
