package event_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/stretchr/testify/require"
)

// TestCloseWithFinalDrainsBeforeSnapshot verifies the final event follows all
// admitted work and that concurrent publication cannot extend the drain.
func TestCloseWithFinalDrainsBeforeSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := testBus(t)
		client := b.Client("owner")
		started, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		var received []event.Envelope
		_, err := client.Observe(event.ListenerOptions{Name: "final"}, func(_ context.Context, e event.Envelope) error {
			if e.Data == (sample{1}) {
				close(started)
				<-release
			}
			received = append(received, e)
			return nil
		})
		require.NoError(t, err)
		require.NoError(t, client.Publish(t.Context(), sample{1}))
		<-started
		snapshots := make(chan error, 1)
		finished := make(chan error, 1)
		go func() {
			finished <- b.CloseWithFinal(t.Context(), "shutdown", func(err error) any {
				snapshots <- err
				return sample{2}
			})
		}()
		synctest.Wait()
		require.Empty(t, snapshots)
		require.ErrorIs(t, client.Publish(t.Context(), sample{3}), event.ErrClosed)
		_, err = client.Observe(event.ListenerOptions{Name: "late"}, func(context.Context, event.Envelope) error { return nil })
		require.ErrorIs(t, err, event.ErrClosed)
		unblock()
		require.NoError(t, <-finished)
		require.NoError(t, <-snapshots)
		require.Len(t, received, 2)
		require.Equal(t, sample{1}, received[0].Data)
		require.Equal(t, sample{2}, received[1].Data)
		require.Equal(t, "shutdown", received[1].Source)
		require.False(t, received[1].Time.IsZero())
		require.ErrorIs(t, b.CloseWithFinal(t.Context(), "shutdown", func(error) any {
			t.Fatal("a closed bus must not create a second terminal event")
			return nil
		}), event.ErrClosed)
	})
}

// TestCloseWithFinalReportsDrainTimeout verifies the factory sees the same drain
// error as the caller even when an active listener honors cancellation.
func TestCloseWithFinalReportsDrainTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := testBus(t)
		started := make(chan struct{})
		_, err := event.Subscribe[sample](b.Client("owner"), event.ListenerOptions{Name: "slow", Timeout: time.Hour}, func(ctx context.Context, _ sample) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
		require.NoError(t, err)
		require.NoError(t, b.Client("owner").Publish(t.Context(), sample{1}))
		<-started
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		var snapshotErr error
		err = b.CloseWithFinal(ctx, "shutdown", func(err error) any {
			snapshotErr = err
			return sample{2}
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorIs(t, snapshotErr, context.DeadlineExceeded)
		require.NoError(t, b.Close(t.Context()))
	})
}

// TestCloseWithFinalDeliveryIsBestEffort verifies terminal observation cannot
// change an already finalized outcome or leave a cooperative callback running.
func TestCloseWithFinalDeliveryIsBestEffort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := testBus(t)
		stopped := make(chan struct{})
		_, err := event.Subscribe[sample](b.Client("owner"), event.ListenerOptions{Name: "final", Timeout: time.Hour}, func(ctx context.Context, _ sample) error {
			<-ctx.Done()
			close(stopped)
			return ctx.Err()
		})
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		var snapshotErr error
		require.NoError(t, b.CloseWithFinal(ctx, "shutdown", func(err error) any {
			snapshotErr = err
			return sample{2}
		}))
		require.NoError(t, snapshotErr)
		<-stopped
		require.NoError(t, b.Close(t.Context()))
	})
}

// TestCloseWithFinalValidationAndPanic verifies invalid input leaves admission
// open and a failing factory still closes and joins its listener workers.
func TestCloseWithFinalValidationAndPanic(t *testing.T) {
	b := testBus(t)
	client := b.Client("owner")
	var received []sample
	_, err := event.Subscribe[sample](client, event.ListenerOptions{Name: "watch"}, func(_ context.Context, e sample) error {
		received = append(received, e)
		return nil
	})
	require.NoError(t, err)
	require.ErrorIs(t, b.CloseWithFinal(t.Context(), "", func(error) any { return nil }), event.ErrInvalidOptions)
	require.ErrorIs(t, b.CloseWithFinal(t.Context(), "owner", nil), event.ErrInvalidOptions)
	require.NoError(t, client.Publish(t.Context(), sample{1}))
	require.PanicsWithValue(t, "snapshot failed", func() {
		_ = b.CloseWithFinal(t.Context(), "owner", func(error) any { panic("snapshot failed") })
	})
	require.Equal(t, []sample{{1}}, received)
	require.ErrorIs(t, client.Publish(t.Context(), sample{2}), event.ErrClosed)
}
