package app

import (
	"database/sql"
	"testing"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/session"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// TestIndependentSQLSessions leaves the injected storage connection caller-owned.
func TestIndependentSQLSessions(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	store, err := session.NewSQLStore(db, database.SQLite)
	require.NoError(t, err)
	require.NoError(t, store.EnsureSchema(t.Context()))
	provider, err := session.New(session.Options{Store: store})
	require.NoError(t, err)
	a := newSQLFreeApp(t, func(o *Options) {
		o.Cache = nil
		o.Queue = nil
		o.Sessions = provider
		o.Config = newFakeConfig(map[string]string{"SESSION_LIFETIME": "invalid"})
	})
	require.Nil(t, a.DB())
	require.Nil(t, a.Cache())
	require.Same(t, provider, a.Sessions())
	require.NoError(t, a.Setup(t.Context()))
	require.NoError(t, a.Boot(t.Context()))
	data, err := provider.Create(t.Context())
	require.NoError(t, err)
	data.Put("name", "alice")
	token, err := data.Save(t.Context())
	require.NoError(t, err)
	require.NoError(t, a.Shutdown(t.Context()))
	require.NoError(t, db.PingContext(t.Context()))
	loaded, err := provider.Load(t.Context(), token)
	require.NoError(t, err)
	value, _ := loaded.Get("name")
	require.Equal(t, "alice", value)
}
