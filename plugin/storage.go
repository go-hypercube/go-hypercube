package plugin

import "github.com/go-hypercube/go-hypercube/storage"

// Storage returns the host application's shared typed storage manager.
func (app *App) Storage() *storage.Manager { return Resolve[*storage.Manager](*app) }
