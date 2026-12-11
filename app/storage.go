package app

import "github.com/go-hypercube/go-hypercube/storage"

// Storage returns the shared typed storage manager, empty when unconfigured.
// The application does not close its caller-owned drivers during shutdown.
func (app *App) Storage() *storage.Manager { return Resolve[*storage.Manager](app) }
