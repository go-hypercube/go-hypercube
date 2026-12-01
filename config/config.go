// Package config provides explicit lookups and validated typed configuration.
package config

import (
	"errors"
	"fmt"
)

var (
	ErrMissingKey   = errors.New("configuration key is missing")
	ErrInvalidValue = errors.New("configuration value is invalid")
)

type Config interface {
	Lookup(key string) (string, bool)
	// ReadString returns an empty string for missing keys. Use Lookup to
	// distinguish a missing key from an explicitly empty value.
	ReadString(key string) string
	ReadInt(key string) (int64, error)
	ReadFloat(key string) (float64, error)
}

// StringOr returns fallback only when key is absent. Empty values are preserved.
func StringOr(c Config, key, fallback string) string {
	if v, ok := c.Lookup(key); ok {
		return v
	}
	return fallback
}

func IntOr(c Config, key string, fallback int64) (int64, error) {
	v, err := c.ReadInt(key)
	if errors.Is(err, ErrMissingKey) {
		return fallback, nil
	}
	return v, err
}

func FloatOr(c Config, key string, fallback float64) (float64, error) {
	v, err := c.ReadFloat(key)
	if errors.Is(err, ErrMissingKey) {
		return fallback, nil
	}
	return v, err
}

// Require validates presence and rejects empty values for required settings.
func Require(c Config, keys ...string) error {
	var errs []error
	for _, key := range keys {
		value, ok := c.Lookup(key)
		if !ok {
			errs = append(errs, fmt.Errorf("%s: %w", key, ErrMissingKey))
		} else if value == "" {
			errs = append(errs, fmt.Errorf("%s: %w", key, ErrInvalidValue))
		}
	}
	return errors.Join(errs...)
}
