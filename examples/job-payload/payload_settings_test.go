package jobpayload

import (
	"bytes"
	"encoding/base64"
	"testing"

	"github.com/go-hypercube/go-hypercube/config"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/stretchr/testify/require"
)

// TestPayloadSettings validates example settings and purpose-derived encrypted payloads.
func TestPayloadSettings(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	for _, suffix := range []string{"APP_PREVIOUS_KEYS=null", "APP_PREVIOUS_KEYS='[\"bad\"]'", "JOB_PAYLOAD_REQUIRE_ALL=invalid"} {
		c, err := config.NewEnvConfigFromString("APP_KEY=" + key + "\n" + suffix)
		require.NoError(t, err)
		_, err = payloadOptions(c)
		require.Error(t, err)
	}
	c, err := config.NewEnvConfigFromString("APP_KEY=" + key + "\nAPP_PREVIOUS_KEYS='[]'\nJOB_PAYLOAD_REQUIRE_ALL=true")
	require.NoError(t, err)
	p, err := payloadOptions(c)
	require.NoError(t, err)
	require.True(t, p.RequireAll())
	masters, err := config.AppKeys(c)
	require.NoError(t, err)
	keys, err := masters.Derive("job-payload")
	require.NoError(t, err)
	expected, err := payload.FromKeys(keys, false)
	require.NoError(t, err)
	m := payload.Metadata{MessageID: "one", QueueName: "jobs", JobName: "example"}
	sealed, err := p.Seal(t.Context(), m, []byte("private"))
	require.NoError(t, err)
	plain, err := expected.Open(t.Context(), m, sealed)
	require.NoError(t, err)
	require.Equal(t, "private", string(plain))
}
