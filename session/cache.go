package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
)

// CacheStore persists sessions in the injected cache. Eviction loses sessions.
type CacheStore struct {
	// Cache remains caller-owned.
	Cache cache.Cache
}

// Load decodes a cache entry without extending its TTL.
func (s CacheStore) Load(ctx context.Context, key string) (Record, error) {
	value, err := s.Cache.Get(ctx, key)
	if errors.Is(err, cache.ErrNotFound) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	var r Record
	err = json.Unmarshal([]byte(value), &r)
	return r, err
}

// Save serializes a record with a TTL bounded by its absolute expiry.
func (s CacheStore) Save(ctx context.Context, key string, r Record) error {
	ttl := time.Until(r.ExpiresAt)
	if ttl <= 0 {
		return s.Delete(ctx, key)
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.Cache.Set(ctx, key, string(b), ttl)
}

// Delete removes the cache record.
func (s CacheStore) Delete(ctx context.Context, key string) error { return s.Cache.Delete(ctx, key) }

// CachedStore reads cache first and persists the authoritative store first.
// Stale reads, including revocation, can last until the cache entry expires.
type CachedStore struct {
	// Primary is normally SQLStore.
	Primary Store
	// Cache supplies optional acceleration; failures fall back to Primary.
	Cache cache.Cache
	// TTL bounds staleness and defaults to 30 seconds.
	TTL time.Duration
	// Logger receives cache failure reports without credential or data values.
	Logger *slog.Logger
}

// cacheKey isolates cached copies from cache-only provider records.
func (s CachedStore) cacheKey(key string) string { return "session:cached:" + key }

// report records an acceleration failure while preserving primary-store semantics.
func (s CachedStore) report(ctx context.Context, err error) {
	if err != nil {
		logger := s.Logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.WarnContext(ctx, "session cache unavailable", "error", err)
	}
}

// fill caches a record for a bounded interval measured from the primary operation's
// start. Delayed readers cannot extend the stale-data window indefinitely.
func (s CachedStore) fill(ctx context.Context, key string, r Record, started time.Time) {
	ttl := s.TTL
	if ttl == 0 {
		ttl = 30 * time.Second
	}
	ttl = min(time.Until(started.Add(ttl)), time.Until(r.ExpiresAt))
	if ttl <= 0 {
		return
	}
	b, err := json.Marshal(r)
	if err == nil {
		err = s.Cache.Set(ctx, s.cacheKey(key), string(b), ttl)
	}
	s.report(ctx, err)
}

// Load checks cache before the authoritative store, falling back on cache errors.
func (s CachedStore) Load(ctx context.Context, key string) (Record, error) {
	started := time.Now()
	r, err := (CacheStore{s.Cache}).Load(ctx, s.cacheKey(key))
	if err == nil && r.ExpiresAt.After(time.Now()) {
		return r, nil
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		s.report(ctx, err)
	}
	if err = ctx.Err(); err != nil {
		return Record{}, err
	}
	r, err = s.Primary.Load(ctx, key)
	if err != nil {
		return Record{}, err
	}
	s.fill(ctx, key, r, started)
	return r, nil
}

// Save writes Primary before refreshing the cached copy.
func (s CachedStore) Save(ctx context.Context, key string, r Record) error {
	started := time.Now()
	if s.TTL < 0 {
		return fmt.Errorf("%w: cache TTL", ErrInvalidOptions)
	}
	if err := s.Primary.Save(ctx, key, r); err != nil {
		return err
	}
	s.fill(ctx, key, r, started)
	return nil
}

// Delete removes the authoritative value before invalidating its cached copy.
func (s CachedStore) Delete(ctx context.Context, key string) error {
	if err := s.Primary.Delete(ctx, key); err != nil {
		return err
	}
	s.report(ctx, s.Cache.Delete(ctx, s.cacheKey(key)))
	return nil
}

// Validate checks the cache dependency before provider construction.
func (s CacheStore) Validate() error {
	if reflectutil.IsNil(s.Cache) {
		return fmt.Errorf("%w: %w", ErrInvalidOptions, cache.ErrCacheRequired)
	}
	return nil
}

// Validate rejects incomplete combined storage and negative TTLs.
func (s CachedStore) Validate() error {
	if reflectutil.IsNil(s.Cache) {
		return fmt.Errorf("%w: %w", ErrInvalidOptions, cache.ErrCacheRequired)
	}
	if reflectutil.IsNil(s.Primary) || s.TTL < 0 {
		return fmt.Errorf("%w: primary, cache and nonnegative TTL required", ErrInvalidOptions)
	}
	if v, ok := s.Primary.(interface{ Validate() error }); ok {
		return v.Validate()
	}
	return nil
}
