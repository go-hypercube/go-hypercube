package session

import (
	"errors"
	"testing"

	"github.com/go-hypercube/go-hypercube/cache"
)

// TestProviderDependencyErrors checks nil and invalid providers without storage I/O.
func TestProviderDependencyErrors(t *testing.T) {
	var p *Provider
	if !errors.Is(p.Validate(), ErrProviderRequired) {
		t.Fatal("nil provider accepted")
	}
	if !errors.Is((&Provider{}).Validate(), ErrInvalidOptions) {
		t.Fatal("zero provider accepted")
	}
	for _, store := range []Store{CacheStore{}, CachedStore{Primary: CacheStore{}}} {
		_, err := New(Options{Store: store})
		if !errors.Is(err, cache.ErrCacheRequired) || !errors.Is(err, ErrInvalidOptions) {
			t.Fatal(err)
		}
	}
}
