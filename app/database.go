package app

import (
	"fmt"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/internal/dbstore"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/queue"
)

// dbStore returns a store using the app's database connection and dialect.
func (app *App) dbStore() dbstore.Store {
	return dbstore.Store{DB: app.database, Dialect: app.dialect}
}

// requireDatabase checks SQL availability and configuration without I/O.
func (app *App) requireDatabase(operation string) error {
	if app.database == nil {
		return fmt.Errorf("%s: %w", operation, database.ErrDatabaseRequired)
	}
	if err := app.dialect.Validate(); err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	return nil
}

// validatePluginRequirements checks SQL, cache and queue declarations before registration begins.
// Registrations are frozen; no lock is held while invoking plugin methods.
func (app *App) validatePluginRequirements() error {
	for _, p := range app.plugins {
		if required, ok := p.(plugin.DatabaseRequirer); ok && required.RequiresDatabase() {
			if err := app.requireDatabase(fmt.Sprintf("plugin %q", p.Name())); err != nil {
				return err
			}
		}
		if r, ok := p.(plugin.CacheRequirer); ok && r.RequiresCache() && app.cache == nil {
			return fmt.Errorf("plugin %q: %w", p.Name(), cache.ErrCacheRequired)
		}
		if r, ok := p.(plugin.QueueRequirer); ok && r.RequiresQueue() && app.queue == nil {
			return fmt.Errorf("plugin %q: %w", p.Name(), queue.ErrQueueRequired)
		}
	}
	return nil
}
