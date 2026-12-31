package cmd

import (
	"context"

	"github.com/go-hypercube/go-hypercube/namespaced"
)

// Command is a named, runnable unit of work registered with the
// framework or a plugin. Run receives an *App scoped to this command
// (with access to the database, cache, and service container) and may
// return an arbitrary result value alongside an error.
type Command interface {
	// Name returns the unique identifier for this command within its
	// namespace.
	Name() string

	// Run executes the command's logic and returns a result value (which
	// may be nil) and an error if execution failed.
	Run(context.Context, *App) (any, error)
}

func NewNamespaced(namespace string, cmd Command) *namespaced.Namespaced[Command] {
	return &namespaced.Namespaced[Command]{
		Namespace: namespace,
		Item:      cmd,
	}
}

// BootPolicy optionally permits administrative commands to run after Setup without Boot.
// Commands without this capability retain normal boot behavior.
type BootPolicy interface {
	// RequiresBoot reports whether plugin background workers must be started.
	RequiresBoot() bool
}

// PartialResult marks a command result safe to serialize even when the command fails.
// Implementations must expose only nonsensitive diagnostics, never business data or secrets.
type PartialResult interface {
	// PartialResult opts this result into error-path reporting.
	PartialResult()
}
