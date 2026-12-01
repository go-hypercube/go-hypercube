//go:build cgo

package app

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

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

func testSeederClaims(t *testing.T, firstDB, otherDB *sql.DB, dialect database.Dialect) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	first := &App{database: firstDB, dialect: dialect, logger: slog.Default()}
	other := &App{database: otherDB, dialect: dialect, logger: slog.Default()}
	started, proceed := make(chan struct{}), make(chan struct{})
	require.NoError(t, first.RegisterSeeder(contextSeeder{run: func(ctx context.Context) error {
		// The callback must be able to borrow the only connection in its pool.
		var value int
		if err := firstDB.QueryRowContext(ctx, "SELECT 1").Scan(&value); err != nil {
			return err
		}
		close(started)
		select {
		case <-proceed:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}))
	original, replacement := &trackingFakeSeeder{name: "later"}, &trackingFakeSeeder{name: "later"}
	require.NoError(t, first.RegisterSeeder(original))
	competitor := &trackingFakeSeeder{name: "context"}
	require.NoError(t, other.RegisterSeeder(competitor))
	var runErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		runErr = first.RunSeedersForNamespace(ctx, hostAppNamespace, false)
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-started:
	case <-done:
		t.Fatalf("batch ended before first callback: %v", runErr)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	require.ErrorIs(t, other.RunSeeder(ctx, hostAppNamespace, "context", false), ErrSeederRunning)
	require.ErrorIs(t, other.RunSeeder(ctx, hostAppNamespace, "context", true), ErrSeederRunning)
	require.Zero(t, competitor.runs)
	require.NoError(t, first.RegisterSeeder(replacement))
	close(proceed)
	<-done
	require.NoError(t, runErr)
	require.Equal(t, 1, original.runs)
	require.Zero(t, replacement.runs)

	state, err := other.SeederState(ctx)
	require.NoError(t, err)
	require.Len(t, state, 1)
	require.Zero(t, state[0].Pending)
	before := state[0].Statuses[0].RanAt
	require.NotNil(t, before)
	competitor.failErr = assert.AnError
	require.ErrorIs(t, other.RunSeeder(ctx, hostAppNamespace, "context", true), assert.AnError)
	require.NoError(t, other.RunSeeder(ctx, hostAppNamespace, "context", false))
	require.Equal(t, 1, competitor.runs)
	state, err = other.SeederState(ctx)
	require.NoError(t, err)
	require.Equal(t, before, state[0].Statuses[0].RanAt)
	competitor.failErr = nil
	require.NoError(t, other.RunSeeder(ctx, hostAppNamespace, "context", true))
	require.Equal(t, 2, competitor.runs)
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
