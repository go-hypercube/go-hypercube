package main

import (
	"cmp"
	"context"
	"fmt"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/pagination"
)

// position is the complete immutable ordering tuple serialized in cursors.
type position struct {
	// Rank is the primary sort key, normalized to a non-null integer.
	Rank int64 `json:"rank"`
	// ID is the unique tie-breaker.
	ID int64 `json:"id"`
}

// user represents stored application data, including private credential material.
type user struct {
	// ID identifies the row uniquely.
	ID int64
	// Rank is the primary ordering key.
	Rank int64
	// Name is the public display name.
	Name string
	// PasswordHash must never be returned in an API resource.
	PasswordHash string
}

// userResource is the complete allowlist for the public response.
type userResource struct {
	// ID identifies the user.
	ID int64 `json:"id"`
	// Name is the display name.
	Name string `json:"name"`
}

// createUsersTable creates only a new example table; existing tables are rejected.
func createUsersTable(ctx context.Context, db database.DBTX, dialect database.Dialect) error {
	identity := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if dialect == database.Postgres {
		identity = "BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY"
	}
	if dialect == database.MySQL {
		identity = "BIGINT AUTO_INCREMENT PRIMARY KEY"
	}
	_, err := db.ExecContext(ctx, `CREATE TABLE data_helper_users (
 id `+identity+`, tenant_id BIGINT NOT NULL, sort_rank BIGINT NOT NULL,
 name VARCHAR(100) NOT NULL, password_hash VARCHAR(200) NOT NULL)`)
	if err != nil {
		return fmt.Errorf("create example table: %w", err)
	}
	return nil
}

// createUsersIndex supports the tenant-constrained full ordering tuple.
func createUsersIndex(ctx context.Context, db database.DBTX) error {
	_, err := db.ExecContext(ctx, "CREATE INDEX data_helper_users_order ON data_helper_users (tenant_id, sort_rank, id)")
	if err != nil {
		return fmt.Errorf("create example index: %w", err)
	}
	return nil
}

// insertUser binds row values and copies the database-generated identity into u.
func insertUser(ctx context.Context, db database.DBTX, dialect database.Dialect, tenant int64, u *user) error {
	if err := dialect.Validate(); err != nil {
		return err
	}
	query := "INSERT INTO data_helper_users (tenant_id, sort_rank, name, password_hash) VALUES (" + dialect.Placeholder(1) + ", " + dialect.Placeholder(2) + ", " + dialect.Placeholder(3) + ", " + dialect.Placeholder(4) + ")"
	args := []any{tenant, u.Rank, u.Name, u.PasswordHash}
	if dialect == database.Postgres {
		if err := db.QueryRowContext(ctx, query+" RETURNING id", args...).Scan(&u.ID); err != nil {
			return fmt.Errorf("insert example user: %w", err)
		}
		return nil
	}
	result, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("insert example user: %w", err)
	}
	u.ID, err = result.LastInsertId()
	if err != nil {
		return fmt.Errorf("read example user identity: %w", err)
	}
	return nil
}

// fetchUsers reads a forward ascending page for the server-selected example tenant.
func fetchUsers(ctx context.Context, db database.DBTX, dialect database.Dialect, after *position, limit int) ([]user, error) {
	return fetchUsersOrdered(ctx, db, dialect, after, limit, false)
}

// fetchUsersOrdered keeps SQL order, seek direction, and server-side tenant filtering aligned.
func fetchUsersOrdered(ctx context.Context, db database.DBTX, dialect database.Dialect, after *position, limit int, descending bool) ([]user, error) {
	if err := dialect.Validate(); err != nil {
		return nil, err
	}
	order, operator := "ASC", ">"
	if descending {
		order, operator = "DESC", "<"
	}
	args := []any{int64(7)}
	query := "SELECT id, sort_rank, name, password_hash FROM data_helper_users WHERE tenant_id = " + dialect.Placeholder(1)
	if after != nil {
		query += " AND (sort_rank " + operator + " " + dialect.Placeholder(2) + " OR (sort_rank = " + dialect.Placeholder(3) + " AND id " + operator + " " + dialect.Placeholder(4) + "))"
		args = append(args, after.Rank, after.Rank, after.ID)
	}
	args = append(args, limit)
	query += " ORDER BY sort_rank " + order + ", id " + order + " LIMIT " + dialect.Placeholder(len(args))
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("fetch users: %w", err)
	}
	defer rows.Close()
	users := make([]user, 0)
	for rows.Next() {
		var u user
		if err := rows.Scan(&u.ID, &u.Rank, &u.Name, &u.PasswordHash); err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate users: %w", err)
	}
	return users, nil
}

// newUserPaginator couples the complete SQL tuple and comparator for tenant 7.
func newUserPaginator(db database.DBTX, dialect database.Dialect, descending bool) (*pagination.Paginator[user, position], error) {
	if err := dialect.Validate(); err != nil {
		return nil, err
	}
	return pagination.New(pagination.Options[user, position]{
		Scope: fmt.Sprintf("users:tenant-7:rank-id:descending=%t:v1", descending),
		Fetch: func(ctx context.Context, after *position, limit int) ([]user, error) {
			if !descending {
				return fetchUsers(ctx, db, dialect, after, limit)
			}
			return fetchUsersOrdered(ctx, db, dialect, after, limit, true)
		},
		Position: func(u user) position { return position{Rank: u.Rank, ID: u.ID} },
		Compare: func(a, b position) int {
			n := cmp.Compare(a.Rank, b.Rank)
			if n == 0 {
				n = cmp.Compare(a.ID, b.ID)
			}
			if descending {
				return -n
			}
			return n
		},
		ValidatePosition: func(p position) error {
			if p.ID <= 0 {
				return fmt.Errorf("position requires positive id")
			}
			return nil
		},
	})
}

// projectUser explicitly selects public fields without exposing stored credentials.
func projectUser(_ context.Context, u user) (userResource, error) {
	return userResource{ID: u.ID, Name: u.Name}, nil
}
