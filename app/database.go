package app

import (
	"errors"
	"fmt"

	"github.com/go-hypercube/go-hypercube/internal/dbstore"
	"github.com/go-hypercube/go-hypercube/plugin"
)

// dbStore returns a store using the app's database connection and dialect.
func (app *App) dbStore() dbstore.Store {
	return dbstore.Store{DB: app.database, Dialect: app.dialect}
}

// ErrDatabaseRequired indicates a feature needs the application's shared SQL connection.
var ErrDatabaseRequired = errors.New("SQL database is required")

// requireDatabase checks SQL availability and configuration without I/O.
func (app *App) requireDatabase(operation string) error {
	if app.database == nil {
		return fmt.Errorf("%s: %w", operation, ErrDatabaseRequired)
	}
	if err := app.dialect.Validate(); err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	return nil
}

// validatePluginDatabaseRequirements checks declarations before registration begins.
// Registrations are frozen; no lock is held while invoking plugin methods.
func (app *App) validatePluginDatabaseRequirements() error {
	for _, p := range app.plugins {
		if required, ok := p.(plugin.DatabaseRequirer); ok && required.RequiresDatabase() {
			if err := app.requireDatabase(fmt.Sprintf("plugin %q", p.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
