package session

import (
	"fmt"
	"time"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/config"
)

// FromConfig constructs the default cache provider from SESSION_* settings.
// Applications select SQL, combined storage or JWT through explicit Options.
func FromConfig(c config.Config, backend cache.Cache) (*Provider, error) {
	o := Options{Store: CacheStore{backend}}
	for key, dst := range map[string]*time.Duration{"SESSION_LIFETIME": &o.Lifetime, "SESSION_STORE_TIMEOUT": &o.Timeout} {
		if value, ok := c.Lookup(key); ok {
			d, err := time.ParseDuration(value)
			if err != nil || d <= 0 {
				return nil, fmt.Errorf("%w: %s must be a positive duration", ErrInvalidOptions, key)
			}
			*dst = d
		}
	}
	if value, ok := c.Lookup("SESSION_PREFIX"); ok {
		if value == "" {
			return nil, ErrInvalidOptions
		}
		o.Namespace = value
	}
	return New(o)
}
