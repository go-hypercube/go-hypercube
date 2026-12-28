package jobtest_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/go-hypercube/go-hypercube/job/jobtest"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/stretchr/testify/require"
)

// TestRecorderSnapshotsAndReset catches aliasing and accidental removal of queued work.
func TestRecorderSnapshotsAndReset(t *testing.T) {
	r := jobtest.NewRecorder()
	msg := &queue.Message{QueueName: "default", Namespace: "owner", JobName: "send", Payload: []byte("hello"), Extra: []byte("meta"), DriverData: map[string]string{"private": "discard"}}
	require.NoError(t, r.Push(t.Context(), msg))
	msg.Payload[0] = 'X'
	msg.Extra[0] = 'X'
	got := r.Dispatches()
	require.Equal(t, "hello", string(got[0].Message.Payload))
	require.Equal(t, "meta", string(got[0].Message.Extra))
	require.Nil(t, got[0].Message.DriverData)
	require.NotEmpty(t, got[0].Message.ID)
	got[0].Message.Payload[0] = 'Z'
	require.Equal(t, "hello", string(r.Dispatches()[0].Message.Payload))
	require.True(t, r.AssertDispatchCount(t, "owner", "send", 1))
	r.Reset()
	require.Empty(t, r.Dispatches())
	require.True(t, r.AssertTotalDispatchCount(t, 0))
	popped, err := r.Pop(t.Context(), "default", 1)
	require.NoError(t, err)
	require.Equal(t, "hello", string(popped[0].Payload))
	require.NoError(t, r.Ack(t.Context(), popped...))
}

// TestRecorderOutcomes catches successful counts inflated by failed batch items or cancellations.
func TestRecorderOutcomes(t *testing.T) {
	r := jobtest.NewRecorder()
	first := &queue.Message{ID: "same", Namespace: "owner", JobName: "send"}
	require.NoError(t, r.Push(t.Context(), first))
	err := r.Push(t.Context(), &queue.Message{ID: "same", Namespace: "owner", JobName: "send"}, nil, &queue.Message{Namespace: "owner", JobName: "send"})
	var batch *queue.BatchError
	require.ErrorAs(t, err, &batch)
	got := r.Dispatches()
	require.Len(t, got, 4)
	require.ErrorIs(t, got[1].Error, queue.ErrAlreadyExists)
	require.Nil(t, got[2].Message)
	require.ErrorIs(t, got[2].Error, queue.ErrInvalidArgument)
	require.NoError(t, got[3].Error)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, r.Push(ctx, &queue.Message{Namespace: "owner", JobName: "send"}), context.Canceled)
	require.NoError(t, r.Push(ctx))
	require.Len(t, r.Dispatches(), 5)
	require.True(t, r.AssertDispatchCount(t, "owner", "send", 2))
	require.True(t, r.AssertTotalDispatchCount(t, 2))
	failed := &assertionT{}
	require.False(t, r.AssertDispatchCount(failed, "owner", "send", 3))
	require.False(t, r.AssertTotalDispatchCount(failed, 3))
	require.Equal(t, 2, failed.failures)
	require.True(t, errors.Is(r.Dispatches()[4].Error, context.Canceled))
}

// TestRecorderConcurrent catches unsynchronized history or dropped concurrent submissions.
func TestRecorderConcurrent(t *testing.T) {
	r := jobtest.NewRecorder()
	var group sync.WaitGroup
	for i := range 40 {
		group.Go(func() {
			err := r.Push(t.Context(), &queue.Message{ID: fmt.Sprint(i), Namespace: "owner", JobName: "send"})
			if err != nil {
				t.Error(err)
			}
			_ = r.Dispatches()
		})
	}
	group.Wait()
	require.True(t, r.AssertDispatchCount(t, "owner", "send", 40))
}

// assertionT captures assertion failures without failing the outer test.
type assertionT struct {
	// failures counts unsuccessful assertions.
	failures int
}

// Helper satisfies the assertion reporter contract.
func (*assertionT) Helper() {}

// Errorf records a failed assertion.
func (t *assertionT) Errorf(string, ...any) { t.failures++ }
