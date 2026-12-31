package console

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/outbox"
	memory "github.com/go-hypercube/hypercube-queue-memory"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// TestOutboxUsageBeforeFactory rejects malformed operator actions before opening resources.
func TestOutboxUsageBeforeFactory(t *testing.T) {
	for _, args := range [][]string{{"outbox", "retry"}, {"outbox", "prune"}, {"outbox", "relay", "--concurrency", "0"}, {"outbox", "relay", "--lease-duration", "1s"}} {
		err := Run(t.Context(), args, Options{Factory: func(context.Context) (*Application, error) { t.Fatal("factory called"); return nil, nil }})
		require.ErrorIs(t, err, ErrUsage)
	}
}

// TestOutboxStatusCommands reports scoped metadata and never implicitly creates schema.
func TestOutboxStatusCommands(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "console.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	p, err := payload.New(payload.Options{ActiveKeyID: "a", Keys: map[string][]byte{"a": make([]byte, 32)}})
	require.NoError(t, err)
	s, err := outbox.New(db, database.SQLite, "console", p)
	require.NoError(t, err)
	require.NoError(t, s.Migrate(t.Context()))
	for _, args := range [][]string{{"outbox", "status", "--json"}, {"outbox", "prune", "--force"}} {
		var output bytes.Buffer
		err := Run(t.Context(), args, Options{Stdout: &output, Factory: func(context.Context) (*Application, error) {
			a, e := app.New(&app.Options{Logger: slog.Default(), Database: db, DatabaseDialect: database.SQLite, Queue: memory.New(), Outbox: s})
			return &Application{App: a}, e
		}})
		require.NoError(t, err)
		require.NotEmpty(t, output.String())
	}
}
