package payload

import (
	"encoding/base64"
	"testing"

	"github.com/go-hypercube/go-hypercube/config"
	"github.com/stretchr/testify/require"
)

func TestFromConfig(t *testing.T) {
	for _, setting := range []string{"JOB_PAYLOAD_REQUIRE_ALL", "JOB_PAYLOAD_ACTIVE_KEY_ID", "JOB_PAYLOAD_KEYS"} {
		t.Setenv(setting, "")
	}
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	for _, tc := range []struct {
		requireAll, active, keys string
		valid                    bool
	}{
		{"false", "test", `{"test":"` + key + `"}`, true},
		{"true", "test", `{"test":"` + key + `"}`, true},
		{"yes", "test", `{"test":"` + key + `"}`, false},
		{"false", "test", `{"test":"` + key + `","test":"` + key + `"}`, false},
		{"false", "test", "{}", false},
		{"false", "", "", false},
	} {
		t.Setenv("JOB_PAYLOAD_REQUIRE_ALL", tc.requireAll)
		t.Setenv("JOB_PAYLOAD_ACTIVE_KEY_ID", tc.active)
		t.Setenv("JOB_PAYLOAD_KEYS", tc.keys)
		c, err := config.NewEnvConfig("")
		require.NoError(t, err)
		p, err := FromConfig(c)
		if tc.valid {
			require.NoError(t, err)
			require.True(t, p.Enabled())
		} else {
			require.ErrorIs(t, err, ErrInvalidOptions)
			require.NotContains(t, err.Error(), key)
		}
	}
}
