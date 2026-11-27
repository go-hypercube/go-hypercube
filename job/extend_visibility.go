package job

import (
	"context"
	"errors"
)

// ErrVisibilityExtensionUnavailable means this scope or queue driver does not
// support renewing the current delivery's visibility.
var ErrVisibilityExtensionUnavailable = errors.New("job visibility extension is unavailable")

// ExtendVisibility resets the current delivery's visibility using the duration
// selected at dispatch. It does not change future attempts or the overall
// JobTimeout deadline. Call it before the handler's lease-based cutoff expires.
// The operation observes both ctx and handler cancellation. On a backend error,
// no additional execution time is granted; a lost delivery cancels the handler.
// Calls after the handler returns fail with queue.ErrNotFound.
//
// The handler context's Deadline is the fixed overall execution deadline.
// Its lease-based cutoff can cancel it earlier: then Err is context.Canceled
// and context.Cause reports context.DeadlineExceeded.
func (app *App) ExtendVisibility(ctx context.Context) error {
	if app.extendVisibility == nil {
		return ErrVisibilityExtensionUnavailable
	}
	return app.extendVisibility(ctx)
}
