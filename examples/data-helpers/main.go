// Run with: go run ./examples/data-helpers
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/pagination"
	"github.com/go-hypercube/go-hypercube/resource"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/mattn/go-sqlite3"
)

// main selects explicit database settings and bounds the complete example run.
func main() {
	driver, dsn, dialect := "sqlite3", ":memory:", database.SQLite
	if selected := os.Getenv("DATA_HELPERS_DRIVER"); selected != "" {
		driver = selected
		dsn = os.Getenv("DATA_HELPERS_DSN")
		dialect = database.Dialect(os.Getenv("DATA_HELPERS_DIALECT"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := run(ctx, driver, dsn, dialect); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run owns its pool and newly created disposable schema, showing all helpers without an app.
func run(ctx context.Context, driver, dsn string, dialect database.Dialect) (err error) {
	if err := dialect.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(dsn) == "" {
		return errors.New("example database DSN is required")
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return fmt.Errorf("open example database: %w", err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping example database: %w", err)
	}
	if err := createUsersTable(ctx, db, dialect); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, cleanupErr := db.ExecContext(cleanup, "DROP TABLE data_helper_users")
		err = errors.Join(err, cleanupErr)
	}()
	if err := createUsersIndex(ctx, db); err != nil {
		return err
	}
	if err := database.WithTx(ctx, db, nil, func(ctx context.Context, tx database.DBTX) error {
		for _, u := range []user{{1, 1, "Ada", "example-private-hash"}, {2, 1, "Grace", "example-private-hash"}, {3, 2, "Ken", "example-private-hash"}} {
			if err := insertUser(ctx, tx, dialect, 7, &u); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	p, err := newUserPaginator(db, dialect, false)
	if err != nil {
		return err
	}
	after := ""
	for {
		page, err := p.Page(ctx, pagination.Request{After: after, Limit: 2})
		if err != nil {
			return err
		}
		doc, err := resource.Paginated(ctx, page, projectUser)
		if err != nil {
			return err
		}
		if err := json.NewEncoder(os.Stdout).Encode(doc); err != nil {
			return err
		}
		if !page.HasMore {
			return nil
		}
		after = page.NextCursor
	}
}
