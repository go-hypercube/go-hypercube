package app

import (
	"context"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/stretchr/testify/require"
)

type contextQueue struct {
	queue.Queue
	delivery *queue.Message
	settled  bool
	acked    bool
}

func (q *contextQueue) Pop(ctx context.Context, _ string, _ int) ([]*queue.Message, error) {
	if q.delivery != nil {
		m := q.delivery
		q.delivery = nil
		return []*queue.Message{m}, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (q *contextQueue) Retry(ctx context.Context, _ ...*queue.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := ctx.Deadline(); !ok {
		return context.DeadlineExceeded
	}
	q.settled = true
	return nil
}

func TestWorkerCancellationReachesHandlerAndStillSettles(t *testing.T) {
	app, _ := newMockApp(t, "postgres")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q := &contextQueue{delivery: &queue.Message{VisibilityTimeout: DefaultVisibilityTimeout, Namespace: "owner", JobName: "wait", Attempt: 1}}
	app.queue = q
	started := make(chan struct{})
	require.NoError(t, app.RegisterJob(&workerJob{name: "wait", handle: func(ctx context.Context, _ *job.App, _ []byte) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}}))
	done := make(chan error, 1)
	go func() { done <- app.Worker(ctx, WorkerOptions{QueueName: "default"}) }()
	select {
	case <-started:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop")
	}
	require.True(t, q.settled)
}

func TestHandlerHasDeadlineAndPreservesValues(t *testing.T) {
	app, _ := newMockApp(t, "postgres")
	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "value")
	q := &contextQueue{}
	app.queue = q
	require.NoError(t, app.RegisterJob(&workerJob{name: "wait", handle: func(ctx context.Context, _ *job.App, _ []byte) error {
		require.Equal(t, "value", ctx.Value(key{}))
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		require.LessOrEqual(t, time.Until(deadline), time.Minute)
		return context.DeadlineExceeded
	}}))
	app.processMessage(ctx, &queue.Message{Namespace: "owner", JobName: "wait", Attempt: 1, VisibilityTimeout: time.Second})
	require.True(t, q.settled)
}

func (q *contextQueue) Ack(ctx context.Context, _ ...*queue.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := ctx.Deadline(); !ok {
		return context.DeadlineExceeded
	}
	q.acked = true
	return nil
}

func TestSuccessfulHandlerIsAcknowledgedDuringCancellation(t *testing.T) {
	app, _ := newMockApp(t, "postgres")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q := &contextQueue{delivery: &queue.Message{VisibilityTimeout: DefaultVisibilityTimeout, Namespace: "owner", JobName: "success", Attempt: 1}}
	app.queue = q
	require.NoError(t, app.RegisterJob(&workerJob{name: "success", handle: func(context.Context, *job.App, []byte) error {
		cancel()
		return nil
	}}))
	require.NoError(t, app.Worker(ctx, WorkerOptions{QueueName: "default"}))
	require.True(t, q.acked)
	require.False(t, q.settled)
}
