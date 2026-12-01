package app

import (
	"errors"
	"fmt"
	"slices"

	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/go-hypercube/go-hypercube/namespaced"
)

var (
	ErrRegistryFrozen        = errors.New("registrations are frozen after setup begins")
	ErrNilRegistration       = errors.New("registered component must not be nil")
	ErrEmptyRegistrationName = errors.New("registered component name must not be empty")
	ErrDuplicateDependency   = errors.New("plugin dependency is declared more than once")
)

// validateRegistrations rejects nil components, including typed nils, and empty
// names, using kind to identify the component type in errors.
func validateRegistrations[T namespaced.Identifiable](kind string, items []T) error {
	for _, item := range items {
		if reflectutil.IsNil(item) {
			return fmt.Errorf("register %s: %w", kind, ErrNilRegistration)
		}
		if item.Name() == "" {
			return fmt.Errorf("register %s: %w", kind, ErrEmptyRegistrationName)
		}
	}
	return nil
}

// snapshotEntries copies the slice and its namespace wrappers while retaining
// references to the underlying components. A nil input remains nil.
func snapshotEntries[T namespaced.Identifiable](entries namespaced.NamespacedSlice[T]) namespaced.NamespacedSlice[T] {
	if entries == nil {
		return nil
	}
	result := make(namespaced.NamespacedSlice[T], len(entries))
	for i, entry := range entries {
		copy := *entry
		result[i] = &copy
	}
	return result
}

// cloneMigration copies a non-nil migration and its Up and Down statement slices
// so changes to the copy do not affect the original.
func cloneMigration(m *migration.Migration) *migration.Migration {
	copy := *m
	copy.Up = slices.Clone(m.Up)
	copy.Down = slices.Clone(m.Down)
	return &copy
}

// Call with stateMu held. Registration is a startup operation.
func (app *App) registrationErrorLocked() error {
	if err := app.executionErrorLocked(); err != nil {
		return err
	}
	if app.phase != phaseNew {
		return ErrRegistryFrozen
	}
	return nil
}
