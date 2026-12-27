package cache

import "errors"

// ErrCacheRequired means the operation requires a supplied cache provider.
var ErrCacheRequired = errors.New("cache is required")
