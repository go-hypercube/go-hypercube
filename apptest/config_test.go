package apptest_test

import (
	"testing"

	"github.com/go-hypercube/go-hypercube/apptest"
	"github.com/go-hypercube/go-hypercube/config"
	"github.com/stretchr/testify/require"
)

// TestConfigSnapshots catches shared maps and environment inheritance.
func TestConfigSnapshots(t *testing.T) {
	t.Setenv("APPTEST_ENV", "ambient")
	values := map[string]string{"string": "hello", "empty": "", "int": "-42", "float": "1.25", "bad": "oops", "nan": "NaN", "inf": "Inf", "overflow": "9223372036854775808"}
	cfg := apptest.NewConfig(values)
	values["string"] = "changed"
	require.Equal(t, "hello", cfg.ReadString("string"))
	_, ok := cfg.Lookup("APPTEST_ENV")
	require.False(t, ok)
	_, ok = cfg.Lookup("empty")
	require.True(t, ok)
	_, ok = cfg.Lookup("missing")
	require.False(t, ok)
	require.Empty(t, cfg.ReadString("missing"))
	n, err := cfg.ReadInt("int")
	require.NoError(t, err)
	require.EqualValues(t, -42, n)
	f, err := cfg.ReadFloat("float")
	require.NoError(t, err)
	require.Equal(t, 1.25, f)
	for _, key := range []string{"bad", "empty", "overflow"} {
		_, err = cfg.ReadInt(key)
		require.ErrorIs(t, err, config.ErrInvalidValue)
	}
	for _, key := range []string{"bad", "empty", "nan", "inf"} {
		_, err = cfg.ReadFloat(key)
		require.ErrorIs(t, err, config.ErrInvalidValue)
	}
	_, err = cfg.ReadInt("missing")
	require.ErrorIs(t, err, config.ErrMissingKey)
	_, err = cfg.ReadFloat("missing")
	require.ErrorIs(t, err, config.ErrMissingKey)
	_, ok = apptest.NewConfig(nil).Lookup("APPTEST_ENV")
	require.False(t, ok)
}
