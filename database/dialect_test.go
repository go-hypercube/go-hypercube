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

// TestDialectBind checks the private SQL template placeholder convention.
func TestDialectBind(t *testing.T) {
	for _, d := range []Dialect{Postgres, MySQL, SQLite} {
		t.Run(string(d), func(t *testing.T) {
			require.Equal(t, "", d.Bind(""))
			require.Equal(t, "SELECT 1", d.Bind("SELECT 1"))
			query := "SELECT ?,?,?,?,?,?,?,?,?,?"
			want := query
			if d == Postgres {
				want = "SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10"
			}
			require.Equal(t, want, d.Bind(query))
			first := "SELECT ?"
			if d == Postgres {
				first = "SELECT $1"
			}
			require.Equal(t, first, d.Bind("SELECT ?"))
		})
	}
}

// TestDialectNowMicros pins the server clock expressions and invalid dialect behavior.
func TestDialectNowMicros(t *testing.T) {
	require.Equal(t, "CAST(EXTRACT(EPOCH FROM clock_timestamp()) * 1000000 AS BIGINT)", Postgres.NowMicros())
	require.Equal(t, "CAST(UNIX_TIMESTAMP(CURRENT_TIMESTAMP(6)) * 1000000 AS SIGNED)", MySQL.NowMicros())
	require.Equal(t, "CAST((julianday('now') - 2440587.5) * 86400000000 AS INTEGER)", SQLite.NowMicros())
	require.NotContains(t, MySQL.NowMicros(), "UTC_TIMESTAMP")
	for _, d := range []Dialect{"", "unknown"} {
		require.Panics(t, func() { d.NowMicros() })
	}
}
