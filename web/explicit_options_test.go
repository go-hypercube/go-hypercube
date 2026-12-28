package web

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLegacyEnvironmentCannotConfigureHTTP verifies options and browser key requirements stay explicit.
func TestLegacyEnvironmentCannotConfigureHTTP(t *testing.T) {
	for key, value := range map[string]string{"HTTP_ADDR": "bad", "HTTP_READ_TIMEOUT": "bad", "HTTP_MAX_BODY_BYTES": "bad", "HTTP_DEVELOPMENT": "true", "SESSION_COOKIE": "legacy", "APP_KEY": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="} {
		t.Setenv(key, value)
	}
	s := New(testApp(t, nil))
	s.API("/api", func(r *Router) { r.Get("/", ok) })
	prepare(t, s)
	require.Equal(t, DefaultOptions(), s.config)
	s = New(testApp(t, nil))
	s.Web(func(r *Router) { r.Get("/", ok) })
	_, err := s.Handler(t.Context())
	require.ErrorContains(t, err, "CSRFKey")
	s = New(testApp(t, nil), WithCSRFKey(bytes.Repeat([]byte{7}, 32)))
	s.Web(func(r *Router) { r.Get("/", ok) })
	prepare(t, s)
}

// TestTypedOptionsValidation rejects invalid timeouts, limits, and browser keys.
func TestTypedOptionsValidation(t *testing.T) {
	for _, change := range []func(*Options){
		func(o *Options) { o.ReadHeaderTimeout = -1 }, func(o *Options) { o.ReadTimeout = 0 },
		func(o *Options) { o.WriteTimeout = -1 }, func(o *Options) { o.IdleTimeout = 0 },
		func(o *Options) { o.ShutdownTimeout = -1 }, func(o *Options) { o.MaxBodyBytes = 0 },
		func(o *Options) { o.Address = "" }, func(o *Options) { o.CSRFKey = make([]byte, 31) },
		func(o *Options) { o.SessionCookie = "bad cookie" },
	} {
		o := DefaultOptions()
		o.CSRFKey = make([]byte, 32)
		change(&o)
		require.Error(t, o.validate(true))
	}
}
