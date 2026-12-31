package config

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/go-hypercube/go-hypercube/appkey"
	"github.com/stretchr/testify/require"
)

// TestAppKeys validates explicit configuration and rejects unsafe retained values.
func TestAppKeys(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	for _, previous := range []string{"[]", "null", "", `["bad"]`, `["` + key + `"]`} {
		t.Run(previous, func(t *testing.T) {
			c, err := NewEnvConfigFromString("APP_KEY=" + key + "\nAPP_PREVIOUS_KEYS='" + previous + "'\n")
			require.NoError(t, err)
			_, err = AppKeys(c)
			if previous == "[]" {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, appkey.ErrInvalid)
			}
		})
	}
}

// TestAppKeysValidation rejects missing, noncanonical and excessive retained input without values.
func TestAppKeysValidation(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	for _, raw := range []string{"", "PRIVATE", key + "\n", key[:len(key)-1], base64.StdEncoding.EncodeToString(make([]byte, 31))} {
		_, err := AppKeys(&envConfig{data: map[string]string{"APP_KEY": raw}})
		require.ErrorIs(t, err, appkey.ErrInvalid)
		require.NotContains(t, err.Error(), "PRIVATE")
	}
	_, err := AppKeys(nil)
	require.ErrorIs(t, err, appkey.ErrInvalid)
	var previous []string
	for i := byte(2); i < 11; i++ {
		previous = append(previous, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{i}, 32)))
	}
	for _, count := range []int{0, 8, 9} {
		values, err := json.Marshal(previous[:count])
		require.NoError(t, err)
		ring, err := AppKeys(&envConfig{data: map[string]string{"APP_KEY": key, "APP_PREVIOUS_KEYS": string(values)}})
		if count == 9 {
			require.ErrorIs(t, err, appkey.ErrInvalid)
			continue
		}
		require.NoError(t, err)
		keys, err := ring.Derive("job-payload")
		require.NoError(t, err)
		require.Len(t, keys.IDs(), count+1)
	}
}

// TestAppKeysEnvironmentPrecedence preserves explicitly empty environment settings.
func TestAppKeysEnvironmentPrecedence(t *testing.T) {
	t.Setenv("APP_KEY", "")
	c, err := NewEnvConfigFromString("APP_KEY=" + base64.StdEncoding.EncodeToString(make([]byte, 32)))
	require.NoError(t, err)
	_, err = AppKeys(c)
	require.ErrorIs(t, err, appkey.ErrInvalid)
}
