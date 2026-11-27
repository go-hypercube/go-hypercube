package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnvConfig(t *testing.T) {
	clearConfigEnvironment(t, "NAME", "PORT", "RATIO", "MISSING")
	content := `NAME=hypercube
PORT=8080
RATIO=3.14
`
	path := filepath.Join(t.TempDir(), ".env")
	err := os.WriteFile(path, []byte(content), 0o644)
	require.NoError(t, err)

	cfg, err := NewEnvConfig(path)
	assert.NoError(t, err)
	require.NotNil(t, cfg)

	assert.Equal(t, "hypercube", cfg.ReadString("NAME"))
	port, err := cfg.ReadInt("PORT")
	require.NoError(t, err)
	assert.Equal(t, int64(8080), port)
	ratio, err := cfg.ReadFloat("RATIO")
	require.NoError(t, err)
	assert.Equal(t, 3.14, ratio)
	assert.Equal(t, "", cfg.ReadString("MISSING"))
	_, err = cfg.ReadInt("MISSING")
	require.ErrorIs(t, err, ErrMissingKey)
}

func TestEnvConfigFromString(t *testing.T) {
	clearConfigEnvironment(t, "NAME", "PORT", "RATIO", "MISSING")
	content := `NAME=hypercube
PORT=8080
RATIO=3.14
`
	cfg, err := NewEnvConfigFromString(content)

	assert.NoError(t, err)
	assert.Equal(t, "hypercube", cfg.ReadString("NAME"))
	port, err := cfg.ReadInt("PORT")
	require.NoError(t, err)
	assert.Equal(t, int64(8080), port)
	ratio, err := cfg.ReadFloat("RATIO")
	require.NoError(t, err)
	assert.Equal(t, 3.14, ratio)
	assert.Equal(t, "", cfg.ReadString("MISSING"))
	_, err = cfg.ReadInt("MISSING")
	require.ErrorIs(t, err, ErrMissingKey)
}

func TestNewEnvConfigFromReader(t *testing.T) {
	clearConfigEnvironment(t, "NAME", "PORT", "RATIO", "MISSING")
	content := `NAME=hypercube
PORT=8080
RATIO=3.14
`
	cfg, err := NewEnvConfigFromReader(strings.NewReader(content))

	assert.NoError(t, err)
	assert.Equal(t, "hypercube", cfg.ReadString("NAME"))
	port, err := cfg.ReadInt("PORT")
	require.NoError(t, err)
	assert.Equal(t, int64(8080), port)
	ratio, err := cfg.ReadFloat("RATIO")
	require.NoError(t, err)
	assert.Equal(t, 3.14, ratio)
	assert.Equal(t, "", cfg.ReadString("MISSING"))
	_, err = cfg.ReadInt("MISSING")
	require.ErrorIs(t, err, ErrMissingKey)
}

func TestNewEnvConfigFromReader_InvalidContent(t *testing.T) {
	cfg, err := NewEnvConfigFromReader(strings.NewReader(`this is not valid env format"`))
	assert.Error(t, err)
	assert.Nil(t, cfg)
}

// Register restoration with testing before removing the variables. This lets
// constructors exercise dotenv values independently of the host environment.
func clearConfigEnvironment(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
}
