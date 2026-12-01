package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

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
			var workerErr error
			err := a.Worker(ctx, WorkerOptions{
				QueueName:    msg.QueueName,
				OnJobEvent:   func(event JobEvent) { got = append(got, event) },
				ErrorHandler: func(err error) { workerErr = err },
			})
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
				require.Equal(t, want, got[i])
			}
		})
	}
}

func TestWorkerObserverDropsEventsWithoutDelayingSettlementAndDrains(t *testing.T) {
	a, _ := newMockApp(t, "")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		q := &workerQueue{stop: cancel}
		a.queue = q
		var logs bytes.Buffer
		a.logger = slog.New(slog.NewTextHandler(&logs, nil))
		started := make(chan struct{})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		require.NoError(t, a.RegisterJob(plainJob{name: "run", handle: func(context.Context) error {
			// Ensure the observer has consumed the first event before filling the buffer.
			<-started
			return nil
		}}))
		const eventsPerJob = 4
		const jobs = jobEventBufferSize/eventsPerJob + 1
		for range jobs {
			require.NoError(t, a.Dispatch(ctx, "run", nil, job.DispatchConfig{}))
		}
		var events []JobEvent
		done := make(chan error, 1)
		go func() {
			done <- a.Worker(ctx, WorkerOptions{QueueName: "default", OnJobEvent: func(event JobEvent) {
				if len(events) == 0 {
					close(started)
					<-release
				}
				events = append(events, event)
			}})
		}()
		<-ctx.Done() // workerQueue cancels after every job has been settled.
		synctest.Wait()
		require.Len(t, q.acked, jobs)
		require.Empty(t, events)
		select {
		case err := <-done:
			t.Fatalf("Worker returned before the observer finished: %v", err)
		default:
		}

		unblock()
		require.NoError(t, <-done)
		require.Len(t, events, jobEventBufferSize+1)
		require.Contains(t, logs.String(), `msg="job observer events dropped"`)
		require.Contains(t, logs.String(), fmt.Sprintf("count=%d", jobs*eventsPerJob-len(events)))
	})
}

func TestWorkerObserverContinuesAfterCallbackPanic(t *testing.T) {
	a, _ := newMockApp(t, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	q := &workerQueue{stop: cancel}
	a.queue = q
	var logs bytes.Buffer
	a.logger = slog.New(slog.NewTextHandler(&logs, nil))
	require.NoError(t, a.RegisterJob(plainJob{name: "run", handle: func(context.Context) error { return nil }}))
	require.NoError(t, a.Dispatch(ctx, "run", nil, job.DispatchConfig{}))
	var kinds []JobEventKind
	require.NoError(t, a.Worker(ctx, WorkerOptions{QueueName: "default", OnJobEvent: func(event JobEvent) {
		if event.Kind == JobEventPopped {
			panic("observer test")
		}
		kinds = append(kinds, event.Kind)
	}}))
	require.Len(t, q.acked, 1)
	require.Equal(t, []JobEventKind{JobEventHandlerStarted, JobEventHandlerFinished, JobEventAcked}, kinds)
	require.Contains(t, logs.String(), `msg="job observer panicked"`)
}
