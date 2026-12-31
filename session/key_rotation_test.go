package session

import (
	"bytes"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/appkey"
	"github.com/stretchr/testify/require"
)

// TestJWTKeyRotation preserves identified old credentials and retires missing keys.
func TestJWTKeyRotation(t *testing.T) {
	a := bytes.Repeat([]byte{1}, 32)
	b := bytes.Repeat([]byte{2}, 32)
	old, _ := appkey.New(a)
	next, _ := appkey.New(b, a)
	retired, _ := appkey.New(b)
	oldKeys, _ := old.Derive("session-jwt")
	nextKeys, _ := next.Derive("session-jwt")
	retiredKeys, _ := retired.Derive("session-jwt")
	first, err := NewJWTKeyTokens(oldKeys, "app", "api")
	require.NoError(t, err)
	second, err := NewJWTKeyTokens(nextKeys, "app", "api")
	require.NoError(t, err)
	third, err := NewJWTKeyTokens(retiredKeys, "app", "api")
	require.NoError(t, err)
	token, err := first.Generate(t.Context(), time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.NoError(t, second.Validate(t.Context(), token))
	require.ErrorIs(t, third.Validate(t.Context(), token), ErrInvalidToken)
	token, err = second.Generate(t.Context(), time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.NoError(t, third.Validate(t.Context(), token))
	require.Error(t, first.Validate(t.Context(), token))
}
