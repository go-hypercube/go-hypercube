package inspect

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/go-hypercube/go-hypercube/event"
)

// cacheWatcher preserves a caller-owned portable cache's results and ownership.
type cacheWatcher struct {
	// Cache delegates unmodified operations.
	cache.Cache
	// inspector admits detached diagnostic stages.
	inspector *Inspector
}

// Cache decorates a cache without taking ownership or changing backend semantics.
func (i *Inspector) Cache(c cache.Cache) cache.Cache { return &cacheWatcher{Cache: c, inspector: i} }

// start captures an invocation's start and returns an outcome recorder.
func (i *Inspector) start(ctx context.Context, category, title string, data map[string]string) func(error) {
	if event.Suppressed(ctx) {
		return func(error) {}
	}
	ctx = event.StartActivity(ctx)
	a := event.ActivityFrom(ctx)
	started := time.Now()
	o := Observation{ID: a.ID, Category: category, Title: title, Status: "started", Data: data}
	i.Record(ctx, o)
	return func(err error) {
		o.Status = "completed"
		if err != nil {
			o.Status = "failed"
			o.Error = errorDescription(err)
		}
		o.Duration = time.Since(started)
		o.Time = time.Now().UTC()
		i.Record(ctx, o)
	}
}

// Get delegates lookup and records hit/miss without classifying a cache miss as failure.
func (c *cacheWatcher) Get(ctx context.Context, key string) (string, error) {
	data := map[string]string{"key": key}
	finish := c.inspector.start(ctx, "cache", "get", data)
	v, err := c.Cache.Get(ctx, key)
	data["hit"] = strconv.FormatBool(err == nil)
	if c.inspector.options.Previews.CacheValues && err == nil && len(v) <= 8192 {
		data["value"] = v
	}
	if errors.Is(err, cache.ErrNotFound) {
		finish(nil)
	} else {
		finish(err)
	}
	return v, err
}

// Set delegates storage and records values only when explicitly enabled.
func (c *cacheWatcher) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	data := map[string]string{"key": key}
	if c.inspector.options.Previews.CacheValues && len(value) <= 8192 {
		data["value"] = value
	}
	finish := c.inspector.start(ctx, "cache", "set", data)
	err := c.Cache.Set(ctx, key, value, ttl)
	finish(err)
	return err
}

// Delete delegates key removal without retaining backend objects.
func (c *cacheWatcher) Delete(ctx context.Context, key string) error {
	finish := c.inspector.start(ctx, "cache", "delete", map[string]string{"key": key})
	err := c.Cache.Delete(ctx, key)
	finish(err)
	return err
}

// Has records whether a key exists.
func (c *cacheWatcher) Has(ctx context.Context, key string) (bool, error) {
	data := map[string]string{"key": key}
	finish := c.inspector.start(ctx, "cache", "has", data)
	v, err := c.Cache.Has(ctx, key)
	data["hit"] = strconv.FormatBool(v)
	finish(err)
	return v, err
}

// Increment delegates arithmetic without retaining the stored value.
func (c *cacheWatcher) Increment(ctx context.Context, key string, delta int64) (int64, error) {
	finish := c.inspector.start(ctx, "cache", "increment", map[string]string{"key": key})
	v, err := c.Cache.Increment(ctx, key, delta)
	finish(err)
	return v, err
}

// Expire delegates expiration with the backend's original result.
func (c *cacheWatcher) Expire(ctx context.Context, key string, ttl time.Duration) error {
	finish := c.inspector.start(ctx, "cache", "expire", map[string]string{"key": key})
	err := c.Cache.Expire(ctx, key, ttl)
	finish(err)
	return err
}
