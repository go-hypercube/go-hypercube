package appkey

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestPurposeRotation verifies stable separation, retained reads and immutable copies.
func TestPurposeRotation(t *testing.T) {
	a := bytes.Repeat([]byte{1}, 32)
	b := bytes.Repeat([]byte{2}, 32)
	old, err := New(a)
	require.NoError(t, err)
	oldSet, err := old.Derive("jobs")
	require.NoError(t, err)
	ring, err := New(b, a)
	require.NoError(t, err)
	set, err := ring.Derive("jobs")
	require.NoError(t, err)
	k, _ := oldSet.Key(oldSet.ActiveID())
	retained, _ := set.Key(oldSet.ActiveID())
	require.Equal(t, k, retained)
	other, err := ring.Derive("csrf")
	require.NoError(t, err)
	otherKey, _ := other.Key(oldSet.ActiveID())
	require.NotEqual(t, k, otherKey)
	a[0] = 9
	retained[0] = 9
	again, _ := set.Key(oldSet.ActiveID())
	require.Equal(t, k, again)
	ids := set.IDs()
	ids[0] = "changed"
	require.NotEqual(t, ids, set.IDs())
	raw, err := json.Marshal(ring)
	require.NoError(t, err)
	require.Equal(t, `"[redacted application keys]"`, string(raw))
	require.Contains(t, fmt.Sprintf("%#v", set), "redacted")
}

// TestInvalidMasters rejects malformed, repeated and excessive input.
func TestInvalidMasters(t *testing.T) {
	key := make([]byte, 32)
	_, err := New(key, key)
	require.ErrorIs(t, err, ErrInvalid)
	_, err = New(nil)
	require.ErrorIs(t, err, ErrInvalid)
	_, err = New(key, make([][]byte, 9)...)
	require.ErrorIs(t, err, ErrInvalid)
	ring, err := New(key)
	require.NoError(t, err)
	_, err = ring.Derive("bad/purpose")
	require.ErrorIs(t, err, ErrInvalid)
}
