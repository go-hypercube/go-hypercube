//go:build cgo

package app

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/go-hypercube/go-hypercube/database"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSQLiteSeederHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seeders.db")
	open := func() *sql.DB {
		db, err := sql.Open("sqlite3", path)
		require.NoError(t, err)
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { assert.NoError(t, db.Close()) })
		return db
	}
	writer, reader := open(), open()
	_, err := reader.ExecContext(t.Context(), "PRAGMA query_only=ON")
	require.NoError(t, err)
	status := &App{database: reader, dialect: database.SQLite}
	require.NoError(t, status.RegisterSeeder(&trackingFakeSeeder{name: "context"}))
	pending := func(want int) {
		t.Helper()
		state, err := status.SeederState(t.Context())
		require.NoError(t, err)
		require.Len(t, state, 1)
		require.Equal(t, want, state[0].Pending)
	}
	pending(1)
	testSeederClaims(t, writer, open(), database.SQLite)
	pending(0)
}

func TestSeederCompletionAfterCallback(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	app := &App{database: db, dialect: database.SQLite, logger: slog.Default()}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	require.NoError(t, app.RegisterSeeder(contextSeeder{run: func(context.Context) error { cancel(); return nil }}))
	require.NoError(t, app.RunSeeder(ctx, hostAppNamespace, "context", false))
	state, err := app.SeederState(t.Context())
	require.NoError(t, err)
	require.Zero(t, state[0].Pending)

	_, err = db.ExecContext(t.Context(), "CREATE TRIGGER fail_record BEFORE INSERT ON hypercube_seeders BEGIN SELECT RAISE(ABORT,'write failed'); END")
	require.NoError(t, err)
	s := &trackingFakeSeeder{name: "uncertain"}
	require.NoError(t, app.RegisterSeeder(s))
	require.ErrorContains(t, app.RunSeeder(t.Context(), hostAppNamespace, s.name, false), "claim retained")
	require.ErrorIs(t, app.RunSeeder(t.Context(), hostAppNamespace, s.name, true), ErrSeederRunning)
	require.Equal(t, 1, s.runs)
}
