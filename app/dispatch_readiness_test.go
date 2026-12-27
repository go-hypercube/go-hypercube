package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/stretchr/testify/require"
)

// TestDispatchReadiness checks registration, namespace, encryption, and lifecycle without writes.
func TestDispatchReadiness(t *testing.T) {
	a, _ := newMockApp(t, "")
	q := &dispatchQueue{}
	a.queue = q
	requirements := job.DispatchRequirements{PayloadEncryption: true}
	require.ErrorIs(t, a.ValidateDispatch("missing", requirements), job.ErrDispatchUnavailable)
	require.NoError(t, a.RegisterJob(&workerJob{name: "plain"}))
	require.ErrorIs(t, a.ValidateDispatch("plain", requirements), payload.ErrEncryptionRequired)
	a.payloadProtector = testProtector(t, "test")
	require.NoError(t, a.RegisterJob(&protectedJob{workerJob: workerJob{name: "protected"}, required: true}))
	require.NoError(t, a.ValidateDispatch("protected", requirements))
	scope := a.forPlugin(&fakePlugin{name: "other"})
	require.ErrorIs(t, scope.ValidateDispatch("protected", requirements), job.ErrDispatchUnavailable)
	require.Empty(t, q.messages)
	require.NoError(t, a.Shutdown(context.Background()))
	require.ErrorIs(t, a.ValidateDispatch("protected", requirements), ErrShutdown)
	require.ErrorIs(t, a.Dispatch(t.Context(), "protected", nil, job.DispatchConfig{}), job.ErrDispatchUnavailable)
	require.ErrorIs(t, plugin.NewAppForPlugin(&plugin.Options{}).Dispatch(t.Context(), "x", nil, job.DispatchConfig{}), job.ErrDispatchUnavailable)
}

// TestProtectedDispatchError retains error identity without exposing collaborator text.
func TestProtectedDispatchError(t *testing.T) {
	a, _ := newMockApp(t, "")
	cause := errors.New("SECRET_DISPATCH_MARKER")
	a.queue = &dispatchQueue{err: cause}
	a.payloadProtector = testProtector(t, "test")
	require.NoError(t, a.RegisterJob(&protectedJob{workerJob: workerJob{name: "protected"}, required: true}))
	err := a.Dispatch(t.Context(), "protected", nil, job.DispatchConfig{})
	require.ErrorIs(t, err, cause)
	require.False(t, strings.Contains(err.Error(), "SECRET_DISPATCH_MARKER"))
	require.NotErrorIs(t, err, job.ErrDispatchUnavailable)
}

// TestProtectedSettlementError redacts driver errors in logs and event descriptions.
func TestProtectedSettlementError(t *testing.T) {
	a, _ := newMockApp(t, "")
	var logs bytes.Buffer
	a.logger = slog.New(slog.NewTextHandler(&logs, nil))
	msg := &queue.Message{ID: "safe", Namespace: hostAppNamespace, JobName: "protected", PayloadEncoding: queue.PayloadEncodingEncrypted}
	var got JobEvent
	events := newDeliveryEvents(func(e JobEvent) { got = e }, msg, "worker", time.Now())
	a.reportJobSettlement(events, msg, JobEventAcked, JobSettlementAck, "", errors.New("SECRET_SETTLEMENT_MARKER"))
	require.NotContains(t, logs.String(), "SECRET_SETTLEMENT_MARKER")
	require.NotContains(t, got.Error, "SECRET_SETTLEMENT_MARKER")
}

// TestAttemptedDispatchKeepsUncertainty preserves conflicting availability identities after Push.
func TestAttemptedDispatchKeepsUncertainty(t *testing.T) {
	a, _ := newMockApp(t, "")
	a.queue = &dispatchQueue{err: job.ErrDispatchUnavailable}
	require.NoError(t, a.RegisterJob(&workerJob{name: "plain"}))
	err := a.Dispatch(t.Context(), "plain", nil, job.DispatchConfig{})
	require.ErrorIs(t, err, job.ErrDispatchUncertain)
	require.ErrorIs(t, err, job.ErrDispatchUnavailable)
}

// panicPushQueue simulates an enqueue collaborator panicking with private material.
type panicPushQueue struct {
	// Queue supplies unused queue operations.
	queue.Queue
}

// Push panics after control reaches the queue submission boundary.
func (panicPushQueue) Push(context.Context, ...*queue.Message) error { panic("SECRET_PUSH_PANIC") }

// TestProtectedDispatchPanicIsSafe verifies safe returned errors and core dispatch observations.
func TestProtectedDispatchPanicIsSafe(t *testing.T) {
	a, _ := newMockApp(t, "")
	a.queue = panicPushQueue{}
	a.payloadProtector = testProtector(t, "test")
	require.NoError(t, a.RegisterJob(&protectedJob{workerJob: workerJob{name: "protected"}, required: true}))
	events := make(chan job.DispatchEvent, 4)
	_, err := event.Subscribe[job.DispatchEvent](a.Events(), event.ListenerOptions{Name: "protected-panic"}, func(_ context.Context, e job.DispatchEvent) error { events <- e; return nil })
	require.NoError(t, err)
	require.NotPanics(t, func() { err = a.Dispatch(t.Context(), "protected", nil, job.DispatchConfig{}) })
	require.ErrorIs(t, err, job.ErrDispatchUncertain)
	require.ErrorIs(t, err, ErrJobPanicked)
	require.NotContains(t, err.Error(), "SECRET")
	require.NoError(t, a.Shutdown(context.Background()))
	close(events)
	for e := range events {
		require.NotContains(t, e.Error, "SECRET")
		if e.Status != event.Started {
			require.Equal(t, event.Failed, e.Status)
		}
	}
}

// privateObservationError simulates a collaborator overriding its observation description.
type privateObservationError struct{}

// Error returns seeded private diagnostic material.
func (privateObservationError) Error() string { return "SECRET_COLLABORATOR_ERROR" }

// ObservationMessage returns untrusted collaborator metadata.
func (privateObservationError) ObservationMessage() string { return "SECRET_COLLABORATOR_OBSERVATION" }

// TestProtectedDispatchObservationsCannotBeOverridden keeps the outer protected description authoritative.
func TestProtectedDispatchObservationsCannotBeOverridden(t *testing.T) {
	a, _ := newMockApp(t, "")
	a.queue = &dispatchQueue{err: privateObservationError{}}
	a.payloadProtector = testProtector(t, "test")
	require.NoError(t, a.RegisterJob(&protectedJob{workerJob: workerJob{name: "protected"}, required: true}))
	events := make(chan job.DispatchEvent, 4)
	_, err := event.Subscribe[job.DispatchEvent](a.Events(), event.ListenerOptions{Name: "protected-override"}, func(_ context.Context, e job.DispatchEvent) error { events <- e; return nil })
	require.NoError(t, err)
	require.Error(t, a.Dispatch(t.Context(), "protected", nil, job.DispatchConfig{}))
	require.NoError(t, a.Shutdown(context.Background()))
	close(events)
	for e := range events {
		require.NotContains(t, e.Error, "SECRET")
	}
}

// panicSettlementQueue scripts private collaborator panics at each settlement boundary.
type panicSettlementQueue struct {
	// workerQueue retains normal transport behavior for other operations.
	*workerQueue
	// operation selects the failing settlement operation.
	operation JobSettlementOperation
}

// Ack panics only for the selected acknowledgment failure.
func (q *panicSettlementQueue) Ack(ctx context.Context, messages ...*queue.Message) error {
	if q.operation == JobSettlementAck {
		panic("SECRET_ACK_PANIC")
	}
	return q.workerQueue.Ack(ctx, messages...)
}

// Retry panics only for the selected retry failure.
func (q *panicSettlementQueue) Retry(ctx context.Context, messages ...*queue.Message) error {
	if q.operation == JobSettlementRetry {
		panic("SECRET_RETRY_PANIC")
	}
	return q.workerQueue.Retry(ctx, messages...)
}

// DeadLetter panics only for the selected terminal settlement failure.
func (q *panicSettlementQueue) DeadLetter(ctx context.Context, messages ...*queue.Message) error {
	if q.operation == JobSettlementDeadLetter {
		panic("SECRET_DEAD_PANIC")
	}
	return q.workerQueue.DeadLetter(ctx, messages...)
}

// TestProtectedSettlementPanicsAreSafe keeps a broken collaborator from escaping the owned worker.
func TestProtectedSettlementPanicsAreSafe(t *testing.T) {
	for _, operation := range []JobSettlementOperation{JobSettlementAck, JobSettlementRetry, JobSettlementDeadLetter} {
		t.Run(operation.String(), func(t *testing.T) {
			a, _ := newMockApp(t, "")
			var logs bytes.Buffer
			a.logger = slog.New(slog.NewTextHandler(&logs, nil))
			q := &panicSettlementQueue{workerQueue: &workerQueue{}, operation: operation}
			a.queue = q
			a.payloadProtector = testProtector(t, "test")
			j := &protectedJob{workerJob: workerJob{name: "protected", handle: func(context.Context, *job.App, []byte) error {
				if operation == JobSettlementRetry {
					return errors.New("transient")
				}
				if operation == JobSettlementDeadLetter {
					return job.Permanent(errors.New("permanent"))
				}
				return nil
			}}, required: true}
			require.NoError(t, a.RegisterJob(j))
			require.NoError(t, a.Dispatch(t.Context(), "protected", nil, job.DispatchConfig{}))
			msg := q.pending[0]
			msg.Attempt = 1
			events := make(chan JobEvent, 8)
			_, err := event.Subscribe[JobEvent](a.Events(), event.ListenerOptions{Name: "settlement-panic"}, func(_ context.Context, e JobEvent) error { events <- e; return nil })
			require.NoError(t, err)
			require.NotPanics(t, func() { a.processMessage(t.Context(), msg) })
			require.NoError(t, a.Shutdown(context.Background()))
			close(events)
			failed := false
			for e := range events {
				require.NotContains(t, e.Error, "SECRET")
				failed = failed || e.Kind == JobEventSettlementFailed
			}
			require.True(t, failed)
			require.NotContains(t, logs.String(), "SECRET")
		})
	}
}

// invalidLeaseJob declares a deterministically unusable registered visibility configuration.
type invalidLeaseJob struct {
	// protectedJob supplies the encrypted job policy and handler.
	protectedJob
}

// VisibilityTimeout returns an invalid configured lease.
func (*invalidLeaseJob) VisibilityTimeout() time.Duration { return -time.Second }

// TestReadinessRejectsInvalidRegisteredLease checks configuration before queue access.
func TestReadinessRejectsInvalidRegisteredLease(t *testing.T) {
	a, _ := newMockApp(t, "")
	q := &dispatchQueue{}
	a.queue = q
	a.payloadProtector = testProtector(t, "test")
	j := &invalidLeaseJob{protectedJob: protectedJob{workerJob: workerJob{name: "invalid"}, required: true}}
	require.NoError(t, a.RegisterJob(j))
	err := a.ValidateDispatch("invalid", job.DispatchRequirements{PayloadEncryption: true})
	require.ErrorIs(t, err, job.ErrDispatchUnavailable)
	require.ErrorIs(t, err, queue.ErrInvalidArgument)
	require.Empty(t, q.messages)
	require.NoError(t, a.Dispatch(t.Context(), "invalid", nil, job.DispatchConfig{VisibilityTimeout: time.Minute}))
	require.Len(t, q.messages, 1)
	require.Equal(t, time.Minute, q.messages[0].VisibilityTimeout)
}
