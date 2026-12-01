package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/stretchr/testify/require"
)

// processMessage runs the registered job and explicitly commands the queue to
// acknowledge, retry, or dead-letter the current delivery.
func (app *App) processMessage(ctx context.Context, msg *queue.Message) {
	op := WorkerOptions{}
	op.applyDefaults(app)
	if err := app.processMessageWithOptions(ctx, msg, op); err != nil {
		op.ErrorHandler(err)
	}
}

func TestWorkerDeadLettersPermanentFailureOnFirstAttempt(t *testing.T) {
	a, _ := newMockApp(t, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	q := &workerQueue{stop: cancel}
	a.queue = q
	require.NoError(t, a.RegisterJob(plainJob{name: "run", handle: func(context.Context) error {
		return fmt.Errorf("decode job: %w", job.Permanent(errors.New("invalid payload")))
	}}))
	require.NoError(t, a.Dispatch(ctx, "run", nil, job.DispatchConfig{}))
	require.NoError(t, a.Worker(ctx, WorkerOptions{QueueName: "default"}))

	require.Empty(t, q.retried)
	require.Empty(t, q.acked)
	require.Len(t, q.dead, 1)
	require.Equal(t, 1, q.dead[0].Attempt)
	var metadata deadLetterMetadata
	require.NoError(t, json.Unmarshal(q.dead[0].Extra, &metadata))
	require.Equal(t, "decode job: invalid payload", metadata.Error)
}

type leaseTrackingQueue struct {
	*contextQueue
	renewals int
}

func (q *leaseTrackingQueue) ExtendVisibility(context.Context, time.Duration, *queue.Message) error {
	q.renewals++
	return nil
}

func TestWorkerRejectsNonpositiveVisibilityTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		extend  bool
	}{
		{name: "zero"},
		{name: "negative", timeout: -time.Second},
		{name: "zero with extension", extend: true},
		{name: "negative with extension", timeout: -time.Second, extend: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newMockApp(t, "postgres")
			q := &contextQueue{delivery: &queue.Message{
				Namespace: hostAppNamespace, JobName: "run", VisibilityTimeout: tc.timeout,
			}}
			extender := &leaseTrackingQueue{contextQueue: q}
			a.queue = q
			if tc.extend {
				a.queue = extender
			}
			handlerCalls := 0
			require.NoError(t, a.RegisterJob(plainJob{name: "run", handle: func(context.Context) error {
				handlerCalls++
				return nil
			}}))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			err := a.Worker(ctx, WorkerOptions{QueueName: "default"})
			require.ErrorIs(t, err, ErrUnknownVisibilityTimeout)
			require.Zero(t, handlerCalls)
			require.Zero(t, extender.renewals)
			require.False(t, q.acked)
			require.False(t, q.settled)
		})
	}
}
