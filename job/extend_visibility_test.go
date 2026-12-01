package job

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExtendVisibility(t *testing.T) {
	app := NewAppForJob(&Options{})
	require.ErrorIs(t, app.ExtendVisibility(t.Context()), ErrVisibilityExtensionUnavailable)
	want := errors.New("renewal failed")
	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "value")
	app = NewAppForJob(&Options{ExtendVisibility: func(got context.Context) error {
		require.Equal(t, ctx, got)
		return want
	}})
	require.ErrorIs(t, app.ExtendVisibility(ctx), want)
}
