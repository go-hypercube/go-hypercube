// Command inspect demonstrates an explicitly authorized developer workbench.
package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/inspect"
	"github.com/go-hypercube/go-hypercube/web"
	memory "github.com/go-hypercube/hypercube-cache-memory"
	"github.com/mattn/go-sqlite3"
)

// main reports setup or serving failures after owned resources have been released.
func main() {
	if err := run(); err != nil {
		slog.Error("inspect example stopped", "error", err)
		os.Exit(1)
	}
}

// run owns the HTTP server, inspector and optional history connection.
func run() error {
	history := flag.String("history", "", "optional SQLite history path")
	migrate := flag.Bool("migrate-history", false, "explicitly create the SQLite history schema and exit")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var store inspect.Store
	if *history != "" {
		db, err := sql.Open("sqlite3", *history+"?_foreign_keys=on&_busy_timeout=1000")
		if err != nil {
			return err
		}
		defer db.Close() //nolint:errcheck // example resource release.
		if *migrate {
			return inspect.Migrate(ctx, db, database.SQLite)
		}
		store, err = inspect.NewSQLStore(db, database.SQLite, "inspect-example", inspect.StoreOptions{})
		if err != nil {
			return err
		}
	} else if *migrate {
		return errors.New("-migrate-history requires -history")
	}
	key := os.Getenv("INSPECT_ACCESS_KEY")
	if len(key) < 16 {
		return errors.New("set INSPECT_ACCESS_KEY to a private value of at least 16 characters")
	}
	// Replace this policy with application-specific redaction for real data. This
	// example deliberately captures no free-form strings, including errors and SQL.
	inspector, err := inspect.New(inspect.Options{Store: store, Redactor: func(_ context.Context, field, value string) (string, error) {
		switch field {
		case "id", "category", "status", "activity_id", "parent_id", "root_id", "message_id":
			return value, nil
		case "field":
			return field, nil
		default:
			return "[example text omitted]", nil
		}
	}})
	if err != nil {
		return err
	}
	defer inspector.Close(context.Background()) //nolint:errcheck // Close bounds its own wait.
	logger := slog.New(inspector.Handler(slog.NewTextHandler(os.Stdout, nil)))
	sql.Register("inspect-example-sqlite", inspector.Driver(&sqlite3.SQLiteDriver{}))
	db, err := sql.Open("inspect-example-sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer db.Close() //nolint:errcheck // example resource release.
	c := inspector.Cache(memory.New())
	a, err := app.New(&app.Options{Logger: logger, Cache: c})
	if err != nil {
		return err
	}
	if err := inspector.Attach(a); err != nil {
		return err
	}
	s := web.New(a, web.WithAddress("127.0.0.1:8080"))
	// Basic authentication here is for a loopback example. Production hosts should
	// use their authenticated session and transport security in the authorizer.
	s.BeforeRouting(func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			c.Response.Header().Set("WWW-Authenticate", `Basic realm="Inspect"`)
			return next(c)
		}
	})
	if err := inspector.Mount(s, "/inspect", func(r *http.Request) bool {
		user, password, ok := r.BasicAuth()
		return ok && user == "developer" && subtle.ConstantTimeCompare([]byte(password), []byte(key)) == 1
	}); err != nil {
		return err
	}
	s.API("/example", func(r *web.Router) {
		r.Get("/", func(c *web.Context) error {
			ctx := c.Request.Context()
			var result int
			if err := db.QueryRowContext(ctx, "SELECT 42").Scan(&result); err != nil {
				return err
			}
			_, _ = a.Cache().Get(ctx, "example")
			logger.InfoContext(ctx, "example request completed", "result", result)
			return c.JSON(http.StatusOK, map[string]int{"result": result})
		})
	})
	return s.Run(ctx)
}
