package health

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
)

// SQL creates a required PingContext check without taking ownership of db.
func SQL(name string, db *sql.DB) (Check, error) {
	if db == nil || strings.TrimSpace(name) == "" {
		return Check{}, fmt.Errorf("%w: SQL check requires a name and database", ErrInvalidOptions)
	}
	return Check{Name: name, Run: db.PingContext}, nil
}

// Cache creates a required read-only connectivity check. Missing keys succeed.
// It tests reads, not write availability, and does not own store.
func Cache(name string, store cache.Cache) (Check, error) {
	if reflectutil.IsNil(store) || strings.TrimSpace(name) == "" {
		return Check{}, fmt.Errorf("%w: cache check requires a name and provider", ErrInvalidOptions)
	}
	return Check{Name: name, Run: func(ctx context.Context) error { _, err := store.Has(ctx, "__hypercube_health__"); return err }}, nil
}
