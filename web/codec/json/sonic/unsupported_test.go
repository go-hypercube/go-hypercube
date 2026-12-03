//go:build !(amd64 || arm64) || !(linux || darwin || windows) || go1.28

package sonic_test

import (
	"testing"

	"github.com/go-hypercube/go-hypercube/web/codec/json/sonic"
	"github.com/stretchr/testify/require"
)

// TestUnsupportedTargetRejectsCodec verifies unsupported targets never silently
// select a standard-library fallback under Sonic's name.
func TestUnsupportedTargetRejectsCodec(t *testing.T) {
	codec, err := sonic.New()
	require.Nil(t, codec)
	require.ErrorIs(t, err, sonic.ErrUnsupported)
}
