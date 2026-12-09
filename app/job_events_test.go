package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/stretchr/testify/require"
)

type failingAckQueue struct{ *workerQueue }

func (q *failingAckQueue) Ack(_ context.Context, msgs ...*queue.Message) error {
	return &queue.BatchError{Failed: []queue.ItemError{{Msg: msgs[0], Err: queue.ErrNotFound}}}
}

func TestWorkerObservesDeliveryOutcomes(t *testing.T) {
	success := []JobEvent{
		{Kind: JobEventPopped}, {Kind: JobEventHandlerStarted}, {Kind: JobEventHandlerFinished}, {Kind: JobEventAcked},
	}
	transient := errors.New("temporary failure")
	permanent := job.Permanent(errors.New("invalid payload"))
	for _, tc := range []struct {
		name        string
		handlerErrs []error
		failAck     bool
		invalid     bool
		want        []JobEvent
	}{
		{
			name: "ack", handlerErrs: []error{nil}, want: success,
		},
		{
			name: "retry then ack", handlerErrs: []error{transient, nil},
			want: append([]JobEvent{
				{Kind: JobEventPopped},
				{Kind: JobEventHandlerStarted},
				{Kind: JobEventHandlerFinished, Error: transient.Error()},
				{Kind: JobEventRetried, Error: transient.Error()},
			}, success...),
		},
		{
			name: "permanent failure", handlerErrs: []error{permanent},
			want: []JobEvent{
				{Kind: JobEventPopped},
				{Kind: JobEventHandlerStarted},
				{Kind: JobEventHandlerFinished, Error: permanent.Error()},
				{Kind: JobEventDeadLettered, Error: permanent.Error()},
			},
		},
		{
			name: "missing handler",
			want: []JobEvent{
				{Kind: JobEventPopped},
				{Kind: JobEventDeadLettered, Error: fmt.Sprintf("job %q not registered in namespace %q", "run", hostAppNamespace)},
			},
		},
		{
			name: "ack failed", handlerErrs: []error{nil}, failAck: true,
			want: []JobEvent{
				{Kind: JobEventPopped},
				{Kind: JobEventHandlerStarted},
				{Kind: JobEventHandlerFinished},
				{Kind: JobEventSettlementFailed, Error: queue.ErrNotFound.Error(), Operation: JobSettlementAck},
			},
		},
		{
			name: "invalid lease", invalid: true, want: []JobEvent{{Kind: JobEventPopped}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newMockApp(t, "")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			q := &workerQueue{stop: cancel}
			a.queue = q
			if tc.failAck {
				a.queue = &failingAckQueue{workerQueue: q}
			}
			if tc.handlerErrs != nil {
				calls := 0
				require.NoError(t, a.RegisterJob(plainJob{name: "run", handle: func(context.Context) error {
					err := tc.handlerErrs[calls]
					calls++
					return err
				}}))
			}
			msg := &queue.Message{
				ID: "job-1", QueueName: "events", Namespace: hostAppNamespace,
				JobName: "run", VisibilityTimeout: DefaultVisibilityTimeout,
			}
			if tc.invalid {
				msg.VisibilityTimeout = 0
			}
			require.NoError(t, q.Push(ctx, msg))

			var got []JobEvent
			_, listenErr := event.Subscribe[JobEvent](a.Events(), event.ListenerOptions{Name: "jobs"}, func(_ context.Context, e JobEvent) error { got = append(got, e); return nil })
			require.NoError(t, listenErr)
			t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
			var workerErr error
			err := a.Worker(ctx, WorkerOptions{
				QueueName:    msg.QueueName,
				ErrorHandler: func(err error) { workerErr = err },
			})
			require.NoError(t, a.Events().Flush(t.Context()))
			if tc.invalid {
				require.ErrorIs(t, err, ErrUnknownVisibilityTimeout)
				require.ErrorIs(t, workerErr, ErrUnknownVisibilityTimeout)
			} else {
				require.NoError(t, err)
				require.NoError(t, workerErr)
			}
			require.Len(t, got, len(tc.want))
			attempt := 0
			for i, want := range tc.want {
				if want.Kind == JobEventPopped {
					attempt++
				}
				require.False(t, got[i].Time.IsZero())
				if i > 0 {
					require.False(t, got[i].Time.Before(got[i-1].Time))
				}
				want.Time = got[i].Time
				want.MessageID, want.QueueName, want.Namespace, want.JobName = msg.ID, msg.QueueName, msg.Namespace, msg.JobName
				want.Attempt = attempt
				want.ID, want.WorkerID, want.Duration = got[i].ID, got[i].WorkerID, got[i].Duration
				require.NotEmpty(t, got[i].ID)
				require.Equal(t, want, got[i])
			}
		})
	}
}

// TestWorkerObserverDoesNotDelaySettlement verifies shared observers are explicitly drained.
func TestWorkerObserverDoesNotDelaySettlement(t *testing.T) {
	a, _ := newMockApp(t, "")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		q := &workerQueue{stop: cancel}
		a.queue = q
		started, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		require.NoError(t, a.RegisterJob(plainJob{name: "run", handle: func(context.Context) error { <-started; return nil }}))
		var events []JobEvent
		sub, err := event.Subscribe[JobEvent](a.Events(), event.ListenerOptions{Name: "slow", BufferSize: 2}, func(_ context.Context, e JobEvent) error {
			if len(events) == 0 {
				close(started)
				<-release
			}
			events = append(events, e)
			return nil
		})
		require.NoError(t, err)
		require.NoError(t, q.Push(ctx, &queue.Message{ID: "job-1", QueueName: "default", Namespace: hostAppNamespace, JobName: "run", VisibilityTimeout: DefaultVisibilityTimeout}))
		require.NoError(t, a.Worker(ctx, WorkerOptions{QueueName: "default"}))
		require.Len(t, q.acked, 1)
		require.Empty(t, events)
		require.EqualValues(t, 1, sub.Stats().Dropped)
		unblock()
		require.NoError(t, sub.Flush(t.Context()))
		require.Len(t, events, 3)
		require.NoError(t, a.Shutdown(t.Context()))
	})
}

// TestJobEventsObserveOrphanDelivery verifies malformed routing metadata remains observable.
func TestJobEventsObserveOrphanDelivery(t *testing.T) {
	a, _ := newMockApp(t, "")
	got := collectEvents[JobEvent](t, a, "orphans")
	a.queue = &workerQueue{}
	op := WorkerOptions{}
	op.applyDefaults(a)
	err := a.processMessageWithOptions(t.Context(), &queue.Message{ID: "orphan", Namespace: "", JobName: "missing", VisibilityTimeout: time.Minute}, op)
	require.NoError(t, err)
	require.NoError(t, a.Events().Flush(t.Context()))
	require.Len(t, *got, 2)
	require.Equal(t, JobEventPopped, (*got)[0].Kind)
	require.Equal(t, JobEventDeadLettered, (*got)[1].Kind)
	require.Empty(t, (*got)[0].Namespace)
}
