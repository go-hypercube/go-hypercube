package session

import (
	"errors"
	"testing"

	"github.com/go-hypercube/go-hypercube/database"
)

// TestSQLDatabaseRequired checks the shared error through store and provider setup.
func TestSQLDatabaseRequired(t *testing.T) {
	_, constructorErr := NewSQLStore(nil, database.SQLite)
	store := &SQLStore{Dialect: database.SQLite}
	_, providerErr := New(Options{Store: store})
	for name, err := range map[string]error{"constructor": constructorErr, "validate": store.Validate(), "provider": providerErr, "schema": store.EnsureSchema(t.Context())} {
		t.Run(name, func(t *testing.T) {
			if !errors.Is(err, database.ErrDatabaseRequired) {
				t.Fatalf("expected shared database error, got %v", err)
			}
			if !errors.Is(err, ErrInvalidOptions) {
				t.Fatalf("expected invalid session options, got %v", err)
			}
		})
	}
}
