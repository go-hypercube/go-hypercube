package config

import (
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
)

type envConfig struct{ data map[string]string }

// NewEnvConfig snapshots dotenv values with process environment taking
// precedence, including explicitly empty variables. An empty path loads only
// the process environment. It never changes process environment variables.
func NewEnvConfig(filePath string) (Config, error) {
	if filePath == "" {
		return NewEnvConfigFromString("")
	}
	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read dotenv: %w", err)
	}
	return NewEnvConfigFromString(string(content))
}

// NewEnvConfigFromString uses the same precedence as NewEnvConfig.
func NewEnvConfigFromString(content string) (Config, error) {
	return NewEnvConfigFromReader(strings.NewReader(content))
}

func NewEnvConfigFromReader(r io.Reader) (Config, error) {
	content, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read dotenv: %w", err)
	}
	environment := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		environment[key] = value
	}
	data, err := parseDotenv(string(content), environment)
	if err != nil {
		return nil, fmt.Errorf("parse dotenv: %w", err)
	}
	return &envConfig{data: data}, nil
}
func (c *envConfig) Lookup(key string) (string, bool) { v, ok := c.data[key]; return v, ok }
func (c *envConfig) ReadString(key string) string     { return c.data[key] }
func (c *envConfig) ReadInt(key string) (int64, error) {
	raw, ok := c.Lookup(key)
	if !ok {
		return 0, fmt.Errorf("%s: %w", key, ErrMissingKey)
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, ErrInvalidValue)
	}
	return v, nil
}

func (c *envConfig) ReadFloat(key string) (float64, error) {
	raw, ok := c.Lookup(key)
	if !ok {
		return 0, fmt.Errorf("%s: %w", key, ErrMissingKey)
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, fmt.Errorf("%s: %w", key, ErrInvalidValue)
	}
	return v, nil
}
