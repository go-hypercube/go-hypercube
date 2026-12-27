package job

import (
	"context"
	"errors"
	"time"
)

// ErrDispatchUnavailable identifies a definite failure before queue submission.
var ErrDispatchUnavailable = errors.New("job dispatch is unavailable")

// ErrDispatchUncertain means queue submission was attempted without positive acknowledgment.
// It takes precedence over nested availability classifications.
var ErrDispatchUncertain = errors.New("job dispatch outcome is uncertain")

// Dispatch enqueues a registered job in the running job's namespace.
// The caller's context controls the enqueue operation.
func (app *App) Dispatch(ctx context.Context, jobName string, payload []byte, config DispatchConfig) error {
	if app.dispatch == nil {
		return ErrDispatchUnavailable
	}
	return app.dispatch(ctx, jobName, payload, config)
}

// DispatchConfig configures a single job dispatch.
type DispatchConfig struct {
	// Delay is the initial delay before the message becomes visible.
	Delay time.Duration

	// VisibilityTimeout overrides the visibility timeout for this single message.
	// Non-zero wins over the job's declaration; zero falls back to the job
	// declaration and finally to the framework default.
	VisibilityTimeout time.Duration
}

// DispatchRequirements describes the policy a caller requires before enqueueing.
type DispatchRequirements struct {
	// PayloadEncryption requires an encrypted registered job and a usable protector.
	PayloadEncryption bool
}

// DispatchValidator checks dispatch readiness without submitting work.
type DispatchValidator interface {
	// ValidateDispatch validates the scoped registration, queue, and required policy without I/O.
	ValidateDispatch(string, DispatchRequirements) error
}
