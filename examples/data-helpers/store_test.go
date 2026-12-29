package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/pagination"
	"github.com/go-hypercube/go-hypercube/resource"
	"github.com/stretchr/testify/require"
)

// TestSQLDialects runs the identical ownership and traversal scenarios on live databases.
func TestSQLDialects(t *testing.T) {
	for _, tc := range []struct {
		env, driver string
		dialect     database.Dialect
	}{{"POSTGRES_DSN", "pgx", database.Postgres}, {"MYSQL_DSN", "mysql", database.MySQL}} {
		t.Run(string(tc.dialect), func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if dsn == "" {
				t.Skip("set " + tc.env + " for live integration")
			}
			testDataHelpers(t, tc.driver, dsn, tc.dialect)
		})
	}
}

// testDataHelpers proves transaction persistence, tenant isolation, and full tuple traversal.
func testDataHelpers(t *testing.T, driver, dsn string, dialect database.Dialect) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db, err := sql.Open(driver, dsn)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.PingContext(ctx))
	require.NoError(t, createUsersTable(ctx, db, dialect)) // Existing table must fail, never be dropped.
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_, err := db.ExecContext(cleanup, "DROP TABLE data_helper_users")
		require.NoError(t, err)
	})
	require.NoError(t, createUsersIndex(ctx, db))
	fixtures := []user{{1, 1, "Ada", "PRIVATE_HASH"}, {2, 1, "Grace", "PRIVATE_HASH"}, {3, 1, "Linus", "PRIVATE_HASH"}, {4, 2, "Ken", "PRIVATE_HASH"}, {9007199254740993, 9007199254740993, "Large", "PRIVATE_HASH"}}
	require.NoError(t, database.WithTx(ctx, db, nil, func(ctx context.Context, tx database.DBTX) error {
		for _, u := range fixtures {
			if err := insertUser(ctx, tx, dialect, 7, &u); err != nil {
				return err
			}
		}
		return nil
	}))
	failure := errors.New("rollback requested")
	require.ErrorIs(t, database.WithTx(ctx, db, nil, func(ctx context.Context, tx database.DBTX) error {
		if err := insertUser(ctx, tx, dialect, 7, &user{99, 1, "Rollback", "SECRET"}); err != nil {
			return err
		}
		return failure
	}), failure)
	require.NoError(t, insertUser(ctx, db, dialect, 8, &user{88, 9007199254740994, "Other tenant", "SECRET"}))
	require.NoError(t, db.PingContext(ctx))
	for _, descending := range []bool{false, true} {
		for _, size := range []int{1, 2, 100} {
			t.Run(strconv.FormatBool(descending)+"/"+strconv.Itoa(size), func(t *testing.T) {
				p, err := newUserPaginator(db, dialect, descending)
				require.NoError(t, err)
				var ids []int64
				after := ""
				for iteration := 0; iteration < 10; iteration++ {
					page, err := p.Page(ctx, pagination.Request{Limit: size, After: after})
					require.NoError(t, err)
					doc, err := resource.Paginated(ctx, page, projectUser)
					require.NoError(t, err)
					require.Len(t, doc.Data, len(page.Items))
					for _, u := range page.Items {
						ids = append(ids, u.ID)
					}
					if !page.HasMore {
						require.Empty(t, page.NextCursor)
						break
					}
					require.NotEmpty(t, page.NextCursor)
					after = page.NextCursor
				}
				want := []int64{1, 2, 3, 4, 5}
				if descending {
					want = []int64{5, 4, 3, 2, 1}
				}
				require.Equal(t, want, ids)
			})
		}
	}
	p, err := newUserPaginator(db, dialect, false)
	require.NoError(t, err)
	first, err := p.Page(ctx, pagination.Request{Limit: 2})
	require.NoError(t, err)
	require.Equal(t, int64(2), first.Items[1].ID)
	_, err = db.ExecContext(ctx, "DELETE FROM data_helper_users WHERE id = "+dialect.Placeholder(1), 2)
	require.NoError(t, err)
	require.NoError(t, insertUser(ctx, db, dialect, 7, &user{10, 0, "Before boundary", "SECRET"}))
	require.NoError(t, insertUser(ctx, db, dialect, 7, &user{11, 1, "After boundary", "SECRET"}))
	next, err := p.Page(ctx, pagination.Request{Limit: 100, After: first.NextCursor})
	require.NoError(t, err)
	ids := make([]int64, 0, len(next.Items))
	for _, u := range next.Items {
		ids = append(ids, u.ID)
	}
	var insertedID int64
	require.NoError(t, db.QueryRowContext(ctx, "SELECT id FROM data_helper_users WHERE name='After boundary'").Scan(&insertedID))
	require.Equal(t, []int64{3, insertedID, 4, 5}, ids)
	require.False(t, next.HasMore)
	terminal := position{Rank: 9007199254740994, ID: 9007199254740994}
	empty, err := fetchUsers(ctx, db, dialect, &terminal, 2)
	require.NoError(t, err)
	require.Empty(t, empty)
}

// TestRunRequiresDSN rejects missing explicit configuration before any SQL connection is opened.
func TestRunRequiresDSN(t *testing.T) {
	for _, dsn := range []string{"", " \t\n"} {
		// An invalid driver proves validation happens before sql.Open, without
		// relying on local PostgreSQL defaults or making network connections.
		err := run(t.Context(), "driver-must-not-be-opened", dsn, database.Postgres)
		require.ErrorContains(t, err, "DSN is required")
	}
}
