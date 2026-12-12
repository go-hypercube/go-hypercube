package plugin

import "context"

// Shutdowner releases resources owned by a plugin, including goroutines. Hooks
// must honor ctx and tolerate cleanup after partially completed Register or Boot.
type Shutdowner interface {
	// Shutdown releases plugin resources within the context's deadline.
	Shutdown(ctx context.Context, app *App) error
}
