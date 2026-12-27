package queue

import "errors"

// ErrQueueRequired means the operation requires a supplied queue provider.
var ErrQueueRequired = errors.New("queue is required")
