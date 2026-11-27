package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEnvironmentPrecedenceAndSnapshot(t *testing.T) {
	clearConfigEnvironment(t, "HC_REVIEW_FILE")
	t.Setenv("HC_REVIEW_VALUE", "process")
	t.Setenv("HC_REVIEW_EMPTY", "")
	c, err := NewEnvConfigFromString("HC_REVIEW_VALUE=file\nHC_REVIEW_EMPTY=file\nHC_REVIEW_FILE=dotenv\n")
	require.NoError(t, err)
	require.Equal(t, "process", c.ReadString("HC_REVIEW_VALUE"))
	v, ok := c.Lookup("HC_REVIEW_EMPTY")
	require.True(t, ok)
	require.Empty(t, v)
	require.Equal(t, "dotenv", c.ReadString("HC_REVIEW_FILE"))
	t.Setenv("HC_REVIEW_VALUE", "changed")
	require.Equal(t, "process", c.ReadString("HC_REVIEW_VALUE"))
	onlyEnv, err := NewEnvConfig("")
	require.NoError(t, err)
	require.Equal(t, "changed", onlyEnv.ReadString("HC_REVIEW_VALUE"))
}

func TestTypedConfigurationValidationAndDefaults(t *testing.T) {
	clearConfigEnvironment(t, "HC_ZERO", "HC_BAD", "HC_EMPTY", "HC_BIG", "HC_NAN", "HC_INF", "HC_MISSING")
	c, err := NewEnvConfigFromString("HC_ZERO=0\nHC_BAD=oops\nHC_EMPTY=\nHC_BIG=9999999999999999999999999\nHC_NAN=NaN\nHC_INF=Inf")
	require.NoError(t, err)
	v, err := c.ReadInt("HC_ZERO")
	require.NoError(t, err)
	require.Zero(t, v)
	for _, key := range []string{"HC_BAD", "HC_EMPTY", "HC_BIG"} {
		_, err = c.ReadInt(key)
		require.ErrorIs(t, err, ErrInvalidValue)
	}
	for _, key := range []string{"HC_BAD", "HC_EMPTY", "HC_NAN", "HC_INF"} {
		_, err = c.ReadFloat(key)
		require.ErrorIs(t, err, ErrInvalidValue)
	}
	_, err = c.ReadFloat("HC_MISSING")
	require.ErrorIs(t, err, ErrMissingKey)
	v, err = IntOr(c, "HC_MISSING", 12)
	require.NoError(t, err)
	require.Equal(t, int64(12), v)
	_, err = IntOr(c, "HC_BAD", 12)
	require.ErrorIs(t, err, ErrInvalidValue)
	f, err := FloatOr(c, "HC_MISSING", 1.5)
	require.NoError(t, err)
	require.Equal(t, 1.5, f)
	require.Equal(t, "fallback", StringOr(c, "HC_MISSING", "fallback"))
	require.Empty(t, StringOr(c, "HC_EMPTY", "fallback"))
	require.ErrorIs(t, Require(c, "HC_MISSING", "HC_EMPTY"), ErrMissingKey)
	require.ErrorIs(t, Require(c, "HC_MISSING", "HC_EMPTY"), ErrInvalidValue)
	require.NoError(t, Require(c, "HC_ZERO"))
}

func TestEnvironmentOverridesDriveInterpolation(t *testing.T) {
	clearConfigEnvironment(t, "HC_URL", "HC_SINGLE", "HC_VALUE")
	t.Setenv("HC_HOST", "production")
	t.Setenv("HC_LITERAL", "001 $NOT_EXPANDED \\\"quoted\\\"\nnext")
	c, err := NewEnvConfigFromString("HC_HOST=localhost\nHC_URL=http://${HC_HOST}\nHC_SINGLE='${HC_HOST}'\nHC_VALUE=${HC_LITERAL}\n")
	require.NoError(t, err)
	require.Equal(t, "http://production", c.ReadString("HC_URL"))
	require.Equal(t, "${HC_HOST}", c.ReadString("HC_SINGLE"))
	require.Equal(t, c.ReadString("HC_LITERAL"), c.ReadString("HC_VALUE"))
}

func TestDotenvMultilineAndExpansionContext(t *testing.T) {
	clearConfigEnvironment(t, "HC_FROM_ENV", "HC_MULTILINE", "HC_CHAIN", "HC_ZERO", "HC_COPY", "HC_FAKE")
	t.Setenv("HC_OVERRIDE", "from process")
	c, err := NewEnvConfigFromString("export HC_OVERRIDE='file\nHC_FAKE=ignored'\nHC_FROM_ENV=${HC_OVERRIDE}\nHC_MULTILINE=\"line1\nline2\"\nHC_CHAIN=${HC_MULTILINE}\nHC_ZERO=001\nHC_COPY=${HC_ZERO}\n")
	require.NoError(t, err)
	require.Equal(t, "from process", c.ReadString("HC_FROM_ENV"))
	require.Equal(t, "line1\nline2", c.ReadString("HC_MULTILINE"))
	require.Equal(t, c.ReadString("HC_MULTILINE"), c.ReadString("HC_CHAIN"))
	require.Equal(t, "001", c.ReadString("HC_COPY"))
	_, exists := c.Lookup("HC_FAKE")
	require.False(t, exists)
}
