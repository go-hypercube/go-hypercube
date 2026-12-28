package app

import (
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/session"
	"github.com/stretchr/testify/require"
)

// TestLegacyEnvironmentCannotConfigureServices verifies typed construction is independent of process settings.
func TestLegacyEnvironmentCannotConfigureServices(t *testing.T) {
	for key, value := range map[string]string{"SESSION_LIFETIME": "invalid", "SESSION_STORE_TIMEOUT": "invalid", "SESSION_PREFIX": "", "JOB_PAYLOAD_REQUIRE_ALL": "true", "JOB_PAYLOAD_KEYS": "invalid", "JOB_PAYLOAD_ACTIVE_KEY_ID": "legacy"} {
		t.Setenv(key, value)
	}
	a := newSQLFreeApp(t)
	require.NotNil(t, a.Sessions())
	require.False(t, a.payloadProtector.Enabled())
	data, err := a.Sessions().Create(t.Context())
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().Add(2*time.Hour), data.Deadline(), time.Second)
	explicit, err := payload.New(payload.Options{RequireAll: true, ActiveKeyID: "test", Keys: map[string][]byte{"test": make([]byte, 32)}})
	require.NoError(t, err)
	sessions, err := session.New(session.Options{Store: session.CacheStore{Cache: a.Cache()}, Lifetime: time.Hour})
	require.NoError(t, err)
	b := newSQLFreeApp(t, func(o *Options) { o.JobPayloadEncryption = explicit; o.Sessions = sessions })
	require.Same(t, explicit, b.payloadProtector)
	require.Same(t, sessions, b.Sessions())
}
