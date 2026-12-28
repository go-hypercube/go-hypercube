package apptest

import (
	"fmt"
	"maps"
	"math"
	"strconv"

	"github.com/go-hypercube/go-hypercube/config"
)

// mapConfig holds an immutable snapshot with no process-environment fallback.
type mapConfig struct {
	// values contains explicitly supplied settings, including empty strings.
	values map[string]string
}

// NewConfig copies values into an isolated configuration without reading the
// process environment. Typed lookups follow config's missing/invalid semantics.
func NewConfig(values map[string]string) config.Config { return &mapConfig{values: maps.Clone(values)} }

// Lookup distinguishes missing settings from explicitly empty values.
func (c *mapConfig) Lookup(key string) (string, bool) { v, ok := c.values[key]; return v, ok }

// ReadString returns an empty string for a missing key.
func (c *mapConfig) ReadString(key string) string { return c.values[key] }

// ReadInt parses a signed decimal integer or returns config's sentinel errors.
func (c *mapConfig) ReadInt(key string) (int64, error) {
	raw, ok := c.Lookup(key)
	if !ok {
		return 0, fmt.Errorf("%s: %w", key, config.ErrMissingKey)
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, config.ErrInvalidValue)
	}
	return v, nil
}

// ReadFloat parses a finite floating-point value or returns config's sentinel errors.
func (c *mapConfig) ReadFloat(key string) (float64, error) {
	raw, ok := c.Lookup(key)
	if !ok {
		return 0, fmt.Errorf("%s: %w", key, config.ErrMissingKey)
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("%s: %w", key, config.ErrInvalidValue)
	}
	return v, nil
}
