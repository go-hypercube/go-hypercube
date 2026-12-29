package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	"github.com/go-co-op/gocron/v2"
	"github.com/go-hypercube/go-hypercube/cache"
)

// ErrLockCacheRequired indicates a missing cache in scheduler lock configuration.
var ErrLockCacheRequired = errors.New("scheduled cache lock requires a cache")

// LockConfig coordinates one callback, or its enqueue operation, across replicas.
// It does not deduplicate occurrences or protect later queue worker execution.
type LockConfig struct {
	// Cache owns the backend; its caller retains shutdown responsibility.
	Cache cache.Cache
	// TTL bounds callback execution without automatic renewal. Callbacks must
	// observe context cancellation; arbitrary Go code cannot be forcibly stopped.
	TTL time.Duration
	// Key overrides the stable namespace/name key. Include deployment scope.
	Key string
}

// validateLockConfig rejects missing or typed-nil caches and invalid TTLs.
func validateLockConfig(config LockConfig) error {
	if config.Cache == nil {
		return ErrLockCacheRequired
	}
	value := reflect.ValueOf(config.Cache)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		if value.IsNil() {
			return ErrLockCacheRequired
		}
	}
	if config.TTL < time.Millisecond {
		return cache.ErrInvalidLockTTL
	}
	return nil
}

// cacheLockKey encodes component lengths so delimiters cannot cause collisions.
func cacheLockKey(namespace, name string) string {
	return fmt.Sprintf("hypercube:scheduler:%d:%s%d:%s", len(namespace), namespace, len(name), name)
}

// acquireCacheLock bounds backend acquisition and checks conservative local
// expiry before granting permission to start a callback.
func acquireCacheLock(ctx context.Context, config LockConfig) (cache.Lock, time.Time, error) {
	start := time.Now()
	deadline := start.Add(config.TTL)
	if err := ctx.Err(); err != nil {
		return nil, deadline, err
	}
	acquisition, cancel := context.WithTimeout(ctx, min(config.TTL, 5*time.Second))
	defer cancel()
	l, err := config.Cache.Lock(acquisition, config.Key, config.TTL)
	if err == nil {
		switch {
		case ctx.Err() != nil:
			err = ctx.Err()
		case !time.Now().Before(deadline):
			err = cache.ErrLockLost
		case acquisition.Err() != nil:
			err = acquisition.Err()
		case contextDeadlineExpired(acquisition):
			err = context.DeadlineExceeded
		case l == nil:
			err = cache.ErrLockLost
		}
	}
	if err != nil {
		if l != nil {
			_ = releaseCacheLock(l)
		}
		return nil, deadline, err
	}
	return l, deadline, nil
}

// releaseCacheLock uses a fresh bounded context even when work was canceled.
// Transport cleanup failures are logged separately from callback results.
func releaseCacheLock(l cache.Lock) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := l.Release(ctx)
	if err != nil && !errors.Is(err, cache.ErrLockLost) {
		slog.Error("scheduled cache lock cleanup failed", "err", err)
	}
	return err
}

// runCacheLocked wraps callbacks with acquisition, TTL cancellation, and cleanup.
// Its deferred release preserves the scheduler's existing panic behavior.
func runCacheLocked(ctx context.Context, config LockConfig, task func(context.Context) error) (err error) {
	l, deadline, err := acquireCacheLock(ctx, config)
	if err != nil {
		return err
	}
	defer func() {
		if cleanup := releaseCacheLock(l); errors.Is(cleanup, cache.ErrLockLost) {
			err = errors.Join(err, cache.ErrLockLost)
		}
	}()
	execution, cancel := context.WithDeadlineCause(ctx, deadline, cache.ErrLockLost)
	defer cancel()
	if !time.Now().Before(deadline) {
		return cache.ErrLockLost
	}
	if cause := context.Cause(execution); cause != nil {
		return cause
	}
	if contextDeadlineExpired(execution) {
		return context.DeadlineExceeded
	}
	err = task(execution)
	if !time.Now().Before(deadline) {
		return errors.Join(err, cache.ErrLockLost)
	}
	if cause := context.Cause(execution); cause != nil {
		return errors.Join(err, cause)
	}
	return err
}

// cacheLocker adapts cache locks to native gocron extension points.
type cacheLocker struct {
	// config is immutable adapter configuration.
	config LockConfig
	// namespace scopes native job names.
	namespace string
}

// nativeCacheLock holds the underlying owner-safe acquisition.
type nativeCacheLock struct {
	// lock identifies the live owner.
	lock cache.Lock
}

// NewCacheLocker creates a native gocron locker with stable namespace/name keys.
// Native gocron does not pass a lock-derived context to callbacks, and gives its
// elector precedence. Use JobConfig.Lock for cooperative TTL cancellation.
// Neither adapter polls backend ownership; loss is observed on checked operations.
func NewCacheLocker(store cache.Cache, namespace string, ttl time.Duration) (gocron.Locker, error) {
	config := LockConfig{Cache: store, TTL: ttl}
	if err := validateLockConfig(config); err != nil {
		return nil, err
	}
	if namespace == "" {
		return nil, ErrEmptyNamespace
	}
	return &cacheLocker{config: config, namespace: namespace}, nil
}

// Lock acquires one native job name without changing the callback's context.
func (l *cacheLocker) Lock(ctx context.Context, key string) (gocron.Lock, error) {
	config := l.config
	config.Key = cacheLockKey(l.namespace, key)
	handle, _, err := acquireCacheLock(ctx, config)
	if err != nil {
		return nil, err
	}
	return &nativeCacheLock{lock: handle}, nil
}

// Unlock performs bounded cleanup independently of the canceled native context.
func (l *nativeCacheLock) Unlock(context.Context) error {
	err := releaseCacheLock(l.lock)
	if errors.Is(err, cache.ErrLockLost) {
		slog.Error("native scheduled cache lock ownership lost", "err", err)
	}
	return err
}

// contextDeadlineExpired checks wall time even when a context timer is pending.
func contextDeadlineExpired(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && !time.Now().Before(deadline)
}
