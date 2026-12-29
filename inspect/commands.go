package inspect

import (
	"context"
	"database/sql"

	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/database"
)

// migrationCommand holds caller-owned SQL migration dependencies.
type migrationCommand struct {
	// db is the caller-owned history database.
	db *sql.DB
	// dialect selects the migration's SQL syntax.
	dialect database.Dialect
}

// MigrationCommand returns an explicit inspect:migrate framework command.
// Register with app.RegisterCommand; it never runs during construction or Attach.
func MigrationCommand(db *sql.DB, dialect database.Dialect) cmd.Command {
	return &migrationCommand{db: db, dialect: dialect}
}

// Name identifies the administrative migration command.
func (*migrationCommand) Name() string { return "inspect:migrate" }

// Run explicitly creates schema without resetting any database or history.
func (c *migrationCommand) Run(ctx context.Context, _ *cmd.App) (any, error) {
	return nil, Migrate(ctx, c.db, c.dialect)
}
