package app

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/database"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
	memoryqueue "github.com/go-hypercube/hypercube-queue-memory"
	"github.com/stretchr/testify/require"
)

// sqlFreeOptions supplies required dependencies without allocating SQL resources.
func sqlFreeOptions() *Options {
	return &Options{Config: newFakeConfig(nil), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Cache: memorycache.New(), Queue: memoryqueue.New()}
}

// newSQLFreeApp constructs an isolated application with bounded cleanup.
func newSQLFreeApp(t *testing.T, configure ...func(*Options)) *App {
	t.Helper()
	o := sqlFreeOptions()
	for _, apply := range configure {
		apply(o)
	}
	a, err := New(o)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, a.Shutdown(ctx))
	})
	return a
}

// TestNewDatabaseOptions pins both valid SQL modes and incomplete configurations.
func TestNewDatabaseOptions(t *testing.T) {
	for _, hasDB := range []bool{false, true} {
		for _, d := range []database.Dialect{"", database.Postgres, database.MySQL, database.SQLite, "bogus"} {
			t.Run(string(d)+map[bool]string{false: "/absent", true: "/present"}[hasDB], func(t *testing.T) {
				o := sqlFreeOptions()
				o.DatabaseDialect = d
				if hasDB {
					db, _, err := sqlmock.New()
					require.NoError(t, err)
					defer func() { _ = db.Close() }()
					o.Database = db
				}
				a, err := New(o)
				switch {
				case !hasDB && d != "":
					require.ErrorIs(t, err, database.ErrDatabaseRequired)
					require.Nil(t, a)
				case hasDB && (d == "" || d == "bogus"):
					require.ErrorIs(t, err, database.ErrUnsupportedDialect)
					require.Nil(t, a)
				default:
					require.NoError(t, err)
					require.NoError(t, a.Shutdown(t.Context()))
				}
			})
		}
	}
}

// sqlFreeNilCache provides a typed-nil cache dependency for validation tests.
type sqlFreeNilCache struct {
	// Cache supplies the interface methods without an allocated backend.
	cache.Cache
}

// TestSQLFreeRequiredDependencies keeps unrelated dependency validation strict.
func TestSQLFreeRequiredDependencies(t *testing.T) {
	for name, change := range map[string]func(*Options){
		"config": func(o *Options) { o.Config = nil }, "typed config": func(o *Options) { o.Config = (*fakeConfig)(nil) },
		"typed cache": func(o *Options) { o.Cache = (*sqlFreeNilCache)(nil) },
		"typed queue": func(o *Options) { o.Queue = (*workerQueue)(nil) },
		"cache":       func(o *Options) { o.Cache = nil }, "queue": func(o *Options) { o.Queue = nil }, "logger": func(o *Options) { o.Logger = nil },
	} {
		t.Run(name, func(t *testing.T) {
			o := sqlFreeOptions()
			change(o)
			a, err := New(o)
			require.Error(t, err)
			require.Nil(t, a)
		})
	}
}

// TestSQLFreeLifecycle exercises startup and idempotent bounded teardown.
func TestSQLFreeLifecycle(t *testing.T) {
	a := newSQLFreeApp(t)
	require.Nil(t, a.DB())
	require.Equal(t, database.Dialect(""), a.Dialect())
	require.NoError(t, a.Setup(t.Context()))
	require.NoError(t, a.Boot(t.Context()))
	require.NoError(t, a.Shutdown(t.Context()))
	require.NoError(t, a.Shutdown(t.Context()))
}

// TestSQLApplicationRetainsDatabaseOwnership proves shutdown leaves injected SQL open.
func TestSQLApplicationRetainsDatabaseOwnership(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	a := newSQLFreeApp(t, func(o *Options) { o.Database = db; o.DatabaseDialect = database.SQLite })
	require.NoError(t, a.Setup(t.Context()))
	require.NoError(t, a.Boot(t.Context()))
	require.NoError(t, a.Shutdown(t.Context()))
	mock.ExpectPing()
	require.NoError(t, db.PingContext(t.Context()))
	require.NoError(t, mock.ExpectationsWereMet())
}
