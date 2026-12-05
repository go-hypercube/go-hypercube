package session

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/database"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// TestProviderStores exercises every backend with both credential strategies.
func TestProviderStores(t *testing.T) {
	for _, kind := range []string{"cache", "sql", "combined"} {
		for _, strategy := range []string{"random", "jwt"} {
			t.Run(kind+"/"+strategy, func(t *testing.T) {
				db, err := sql.Open("sqlite3", ":memory:")
				require.NoError(t, err)
				defer func() { require.NoError(t, db.Close()) }()
				db.SetMaxOpenConns(1)
				sqlStore, err := NewSQLStore(db, database.SQLite)
				require.NoError(t, err)
				require.NoError(t, sqlStore.EnsureSchema(t.Context()))
				var store Store = CacheStore{newTestCache()}
				if kind == "sql" {
					store = sqlStore
				}
				if kind == "combined" {
					store = CachedStore{Primary: sqlStore, Cache: newTestCache()}
				}
				var tokens TokenStrategy = RandomTokens{}
				if strategy == "jwt" {
					tokens, err = NewJWTTokens([]byte(strings.Repeat("k", 32)), "test", "sessions")
					require.NoError(t, err)
				}
				p, err := New(Options{Store: store, Tokens: tokens})
				require.NoError(t, err)
				s, err := p.Create(t.Context())
				require.NoError(t, err)
				s.Put("name", "Ada")
				s.Put("empty", "")
				s.Flash("notice", "saved")
				token, err := s.Save(t.Context())
				require.NoError(t, err)
				require.NotEmpty(t, token)
				loaded, err := p.Load(t.Context(), token)
				require.NoError(t, err)
				value, ok := loaded.Get("name")
				require.True(t, ok)
				require.Equal(t, "Ada", value)
				value, ok = loaded.Get("empty")
				require.True(t, ok)
				require.Empty(t, value)
				require.Equal(t, "saved", loaded.Flashed("notice"))
				_, err = loaded.Save(t.Context())
				require.NoError(t, err)
				loaded, err = p.Load(t.Context(), token)
				require.NoError(t, err)
				require.Empty(t, loaded.Flashed("notice"))
				require.NoError(t, loaded.Renew(t.Context()))
				replacement, err := loaded.Save(t.Context())
				require.NoError(t, err)
				require.NotEqual(t, token, replacement)
				_, err = p.Load(t.Context(), token)
				require.ErrorIs(t, err, ErrNotFound)
				require.NoError(t, loaded.Invalidate(t.Context()))
				_, err = p.Load(t.Context(), replacement)
				require.ErrorIs(t, err, ErrNotFound)
				_, err = loaded.Save(t.Context())
				require.ErrorIs(t, err, ErrInvalidated)
				bound, err := p.OpenID(t.Context(), "grant", time.Now().Add(time.Hour))
				require.NoError(t, err)
				bound.Put("cart", "one")
				token, err = bound.Save(t.Context())
				require.NoError(t, err)
				require.Empty(t, token)
				bound, err = p.OpenID(t.Context(), "grant", time.Now().Add(time.Hour))
				require.NoError(t, err)
				value, _ = bound.Get("cart")
				require.Equal(t, "one", value)
				_, err = p.Load(t.Context(), "grant")
				require.ErrorIs(t, err, ErrInvalidToken)
				require.NoError(t, sqlStore.PruneExpired(t.Context()))
			})
		}
	}
}

// TestExpiryAndJWTValidation checks deterministic expiry and signature restrictions.
func TestExpiryAndJWTValidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := []byte(strings.Repeat("k", 32))
		jwtTokens, err := NewJWTTokens(key, "issuer", "audience")
		require.NoError(t, err)
		token, err := jwtTokens.Generate(t.Context(), time.Now().Add(time.Minute))
		require.NoError(t, err)
		require.NoError(t, jwtTokens.Validate(t.Context(), token))
		wrong, err := NewJWTTokens([]byte(strings.Repeat("x", 32)), "issuer", "audience")
		require.NoError(t, err)
		require.ErrorIs(t, wrong.Validate(t.Context(), token), ErrInvalidToken)
		wrong, err = NewJWTTokens(key, "other", "audience")
		require.NoError(t, err)
		require.ErrorIs(t, wrong.Validate(t.Context(), token), ErrInvalidToken)
		require.ErrorIs(t, jwtTokens.Validate(t.Context(), "eyJhbGciOiJub25lIn0.e30."), ErrInvalidToken)
		p, err := New(Options{Store: CacheStore{newTestCache()}, Lifetime: time.Minute})
		require.NoError(t, err)
		s, err := p.Create(t.Context())
		require.NoError(t, err)
		s.Put("key", "value")
		opaque, err := s.Save(t.Context())
		require.NoError(t, err)
		time.Sleep(2 * time.Minute) // Virtual time advances without wall-clock synchronization.
		require.ErrorIs(t, jwtTokens.Validate(t.Context(), token), ErrInvalidToken)
		_, err = p.Load(t.Context(), opaque)
		require.ErrorIs(t, err, ErrNotFound)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = s.Save(ctx)
		require.ErrorIs(t, err, context.Canceled)
	})
}

// failingStore injects authoritative errors without any cache fallback.
type failingStore struct {
	// Store supplies unused operations.
	Store
	// failure is returned for writes.
	failure error
}

// Save returns the configured storage failure.
func (s failingStore) Save(context.Context, string, Record) error { return s.failure }

// TestFailedRotationCannotRestoreOldToken prevents a failed replacement write
// from restoring the credential that rotation already removed.
func TestFailedRotationCannotRestoreOldToken(t *testing.T) {
	store := CacheStore{newTestCache()}
	provider, err := New(Options{Store: store})
	require.NoError(t, err)
	original, err := provider.Create(t.Context())
	require.NoError(t, err)
	original.Put("cart", "saved")
	token, err := original.Save(t.Context())
	require.NoError(t, err)
	failure := errors.New("replacement write failed")
	failing, err := New(Options{Store: failingStore{Store: store, failure: failure}})
	require.NoError(t, err)
	loaded, err := failing.Load(t.Context(), token)
	require.NoError(t, err)
	require.ErrorIs(t, loaded.Renew(t.Context()), failure)
	require.True(t, loaded.Destroyed())
	_, err = provider.Load(t.Context(), token)
	require.ErrorIs(t, err, ErrNotFound)
	loaded.Put("cart", "retry")
	_, err = loaded.Save(t.Context())
	require.ErrorIs(t, err, ErrInvalidated)
}

// TestInvalidProviderOptions rejects misconfigured backends at startup.
func TestInvalidProviderOptions(t *testing.T) {
	var nilTokens *JWTTokens
	var nilStore *SQLStore
	for _, options := range []Options{
		{},
		{Store: nilStore},
		{Store: CacheStore{}},
		{Store: CachedStore{Primary: CacheStore{newTestCache()}}},
		{Store: CachedStore{Primary: CacheStore{newTestCache()}, Cache: newTestCache(), TTL: -time.Second}},
		{Store: CacheStore{newTestCache()}, Tokens: nilTokens},
		{Store: CacheStore{newTestCache()}, Lifetime: -time.Second},
		{Store: CacheStore{newTestCache()}, Namespace: "bad namespace"},
	} {
		_, err := New(options)
		require.ErrorIs(t, err, ErrInvalidOptions)
	}
}

// TestCachedStoreStaleness verifies cache hits, expiry and primary write failures.
func TestCachedStoreStaleness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		primary := CacheStore{newTestCache()}
		cached := CachedStore{Primary: primary, Cache: newTestCache(), TTL: 30 * time.Second}
		r := Record{ExpiresAt: time.Now().Add(time.Hour), Values: map[string]string{"v": "old"}}
		require.NoError(t, cached.Save(t.Context(), "id", r))
		require.NoError(t, primary.Delete(t.Context(), "id"))
		_, err := cached.Load(t.Context(), "id")
		require.NoError(t, err)
		time.Sleep(31 * time.Second)
		_, err = cached.Load(t.Context(), "id")
		require.ErrorIs(t, err, ErrNotFound)
		failure := errors.New("database unavailable")
		cached.Primary = failingStore{failure: failure}
		require.ErrorIs(t, cached.Save(t.Context(), "id", r), failure)
		_, err = (CacheStore{cached.Cache}).Load(t.Context(), cached.cacheKey("id"))
		require.ErrorIs(t, err, ErrNotFound)
	})
}

// testCache supplies deterministic expiration without background workers.
type testCache struct {
	// Cache supplies operations the session store never uses.
	cache.Cache
	// mu protects values and expiry maps.
	mu sync.Mutex
	// values retains serialized session records.
	values map[string]string
	// deadlines records cache TTL deadlines.
	deadlines map[string]time.Time
	// failure simulates a backend outage.
	failure error
}

// newTestCache creates a worker-free cache for store behavior tests.
func newTestCache() *testCache {
	return &testCache{values: map[string]string{}, deadlines: map[string]time.Time{}}
}

// Get returns only records whose TTL has not elapsed.
func (c *testCache) Get(ctx context.Context, key string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.failure != nil {
		return "", c.failure
	}
	v, ok := c.values[key]
	if !ok || !c.deadlines[key].After(time.Now()) {
		return "", cache.ErrNotFound
	}
	return v, nil
}

// Set records a value with an absolute TTL deadline.
func (c *testCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.failure != nil {
		return c.failure
	}
	c.values[key] = value
	c.deadlines[key] = time.Now().Add(ttl)
	return nil
}

// Delete removes both the value and its deadline.
func (c *testCache) Delete(ctx context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.failure != nil {
		return c.failure
	}
	delete(c.values, key)
	delete(c.deadlines, key)
	return nil
}

// TestCacheOutageFallback preserves primary reads and writes during acceleration failures.
func TestCacheOutageFallback(t *testing.T) {
	primary := CacheStore{newTestCache()}
	cache := newTestCache()
	cache.failure = errors.New("cache unavailable")
	store := CachedStore{Primary: primary, Cache: cache}
	r := Record{ExpiresAt: time.Now().Add(time.Hour), Values: map[string]string{"v": "data"}}
	require.NoError(t, store.Save(t.Context(), "key", r))
	loaded, err := store.Load(t.Context(), "key")
	require.NoError(t, err)
	require.Equal(t, "data", loaded.Values["v"])
	require.NoError(t, store.Delete(t.Context(), "key"))
	_, err = store.Load(t.Context(), "key")
	require.ErrorIs(t, err, ErrNotFound)
}
