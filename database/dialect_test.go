package database

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDialectValidationAndPlaceholders(t *testing.T) {
	for _, d := range []Dialect{Postgres, MySQL, SQLite} {
		require.NoError(t, d.Validate())
		want := "?"
		if d == Postgres {
			want = "$2"
		}
		require.Equal(t, want, d.Placeholder(2))
	}
	require.ErrorIs(t, Dialect("").Validate(), ErrUnsupportedDialect)
	require.ErrorIs(t, Dialect("unknown").Validate(), ErrUnsupportedDialect)
}
