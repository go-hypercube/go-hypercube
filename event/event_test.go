package event_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/stretchr/testify/require"
)

// sample is a custom immutable event used by the bus tests.
type sample struct{ Number int }

// testBus creates a bus whose workers are always joined by the test.
func testBus(t *testing.T) *event.Bus {
	t.Helper()
	b, err := event.New(event.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, b.Close(context.Background())) })
	return b
}

// TestTypedAndAllSubscriptions verifies type identity, metadata, context and isolation.
func TestTypedAndAllSubscriptions(t *testing.T) {
	b := testBus(t)
	other := testBus(t)
	client := b.Client("orders")
	var typed []sample
	var all []event.Envelope
	type requestKey struct{}
	key := requestKey{}
	sub, err := event.Subscribe[sample](b.Client("observer"), event.ListenerOptions{Name: "typed"}, func(ctx context.Context, value sample) error {
		require.Equal(t, "request-1", ctx.Value(key))
		require.NoError(t, ctx.Err())
		typed = append(typed, value)
		return nil
	})
	require.NoError(t, err)
	_, err = b.Client("observer").Observe(event.ListenerOptions{Name: "all"}, func(_ context.Context, value event.Envelope) error {
		all = append(all, value)
		return nil
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key, "request-1"))
	cancel()
	require.NoError(t, client.Publish(ctx, sample{1}))
	require.NoError(t, client.Publish(ctx, &sample{2}))
	require.NoError(t, other.Client("orders").Publish(ctx, sample{3}))
	require.NoError(t, b.Flush(t.Context()))
	require.Equal(t, []sample{{1}}, typed)
	require.Len(t, all, 2)
	require.Equal(t, "orders", all[0].Source)
	require.False(t, all[0].Time.IsZero())
	require.EqualValues(t, 1, sub.Stats().Delivered)
}

// TestListenerOverflowIsolationAndFlush verifies nonblocking admission and FIFO.
func TestListenerOverflowIsolationAndFlush(t *testing.T) {
	b := testBus(t)
	client := b.Client("owner")
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var slow, fast []int
	sub, err := event.Subscribe[sample](client, event.ListenerOptions{Name: "slow", BufferSize: 2}, func(_ context.Context, value sample) error {
		if value.Number == 0 {
			close(started)
			<-release
		}
		slow = append(slow, value.Number)
		return nil
	})
	require.NoError(t, err)
	_, err = event.Subscribe[sample](client, event.ListenerOptions{Name: "fast"}, func(_ context.Context, value sample) error {
		fast = append(fast, value.Number)
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, client.Publish(t.Context(), sample{0}))
	<-started
	for n := 1; n <= 3; n++ {
		require.NoError(t, client.Publish(t.Context(), sample{n}))
	}
	require.EqualValues(t, 1, sub.Stats().Dropped)
	unblock()
	require.NoError(t, b.Flush(t.Context()))
	require.Equal(t, []int{0, 1, 2}, slow)
	require.Equal(t, []int{0, 1, 2, 3}, fast)
}

// TestListenerFailuresAndNestedPublish verifies errors and panics cannot stop delivery.
func TestListenerFailuresAndNestedPublish(t *testing.T) {
	b := testBus(t)
	client := b.Client("owner")
	sub, err := event.Subscribe[sample](client, event.ListenerOptions{Name: "failures"}, func(ctx context.Context, value sample) error {
		switch value.Number {
		case 1:
			return errors.New("listener failure")
		case 2:
			panic("listener panic")
		case 3:
			return client.Publish(ctx, sample{4})
		}
		return nil
	})
	require.NoError(t, err)
	for n := 1; n <= 3; n++ {
		require.NoError(t, client.Publish(t.Context(), sample{n}))
	}
	require.NoError(t, b.Flush(t.Context()))
	require.NoError(t, b.Flush(t.Context())) // include the nested publication.
	stats := sub.Stats()
	require.EqualValues(t, 4, stats.Delivered)
	require.EqualValues(t, 1, stats.Errors)
	require.EqualValues(t, 1, stats.Panics)
}

// TestCallbackTimeoutAndCloseDeadline verifies cooperative and uncooperative callbacks.
func TestCallbackTimeoutAndCloseDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := testBus(t)
		client := b.Client("owner")
		sub, err := event.Subscribe[sample](client, event.ListenerOptions{Name: "timeout", Timeout: time.Second}, func(ctx context.Context, _ sample) error { <-ctx.Done(); return ctx.Err() })
		require.NoError(t, err)
		require.NoError(t, client.Publish(t.Context(), sample{}))
		require.NoError(t, sub.Flush(t.Context()))
		require.EqualValues(t, 1, sub.Stats().Timeouts)
		require.NoError(t, sub.Close(t.Context()))
		started, release := make(chan struct{}), make(chan struct{})
		stuck, err := event.Subscribe[sample](client, event.ListenerOptions{Name: "stuck"}, func(context.Context, sample) error { close(started); <-release; return nil })
		require.NoError(t, err)
		require.NoError(t, client.Publish(t.Context(), sample{}))
		<-started
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		require.ErrorIs(t, stuck.Close(ctx), context.DeadlineExceeded)
		close(release)
		require.NoError(t, stuck.Close(t.Context()))
	})
}

// TestSubscriptionValidationAndNoReplay verifies invalid registration and closed clients.
func TestSubscriptionValidationAndNoReplay(t *testing.T) {
	b := testBus(t)
	client := b.Client("owner")
	require.NoError(t, client.Publish(t.Context(), sample{1}))
	var received []sample
	handler := func(_ context.Context, value sample) error { received = append(received, value); return nil }
	sub, err := event.Subscribe[sample](client, event.ListenerOptions{Name: "watch"}, handler)
	require.NoError(t, err)
	_, err = event.Subscribe[sample](client, event.ListenerOptions{Name: "watch"}, handler)
	require.ErrorIs(t, err, event.ErrDuplicateListener)
	_, err = event.Subscribe[any](client, event.ListenerOptions{Name: "interface"}, func(context.Context, any) error { return nil })
	require.ErrorIs(t, err, event.ErrInvalidListener)
	_, err = event.Subscribe[sample](client, event.ListenerOptions{Name: "negative", BufferSize: -1}, handler)
	require.ErrorIs(t, err, event.ErrInvalidListener)
	require.ErrorIs(t, client.Publish(t.Context(), (*sample)(nil)), event.ErrNilEvent)
	require.NoError(t, client.Publish(t.Context(), sample{2}))
	require.NoError(t, sub.Close(t.Context()))
	require.Equal(t, []sample{{2}}, received)
	require.NoError(t, client.Publish(t.Context(), sample{3}))
	require.NoError(t, b.Close(t.Context()))
	require.ErrorIs(t, client.Publish(t.Context(), sample{}), event.ErrClosed)
}

// TestConcurrentPublicationAndClose verifies channel ownership during concurrent teardown.
func TestConcurrentPublicationAndClose(t *testing.T) {
	b := testBus(t)
	client := b.Client("owner")
	_, err := client.Observe(event.ListenerOptions{Name: "watch"}, func(context.Context, event.Envelope) error { return nil })
	require.NoError(t, err)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				_ = client.Publish(t.Context(), sample{})
			}
		})
	}
	require.NoError(t, b.Close(t.Context()))
	wg.Wait()
}

// TestConcurrentSubscriptionAndClose verifies worker registration is atomic with teardown.
func TestConcurrentSubscriptionAndClose(t *testing.T) {
	b := testBus(t)
	ready, resume := make(chan struct{}, 8), make(chan struct{})
	failures := make(chan error, 8)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			client := b.Client(strconv.Itoa(i))
			for n := range 20 {
				sub, err := event.Subscribe[sample](client, event.ListenerOptions{Name: "watch"}, func(context.Context, sample) error { return nil })
				if n == 0 {
					ready <- struct{}{}
					<-resume
				}
				if errors.Is(err, event.ErrClosed) {
					return
				}
				if err != nil {
					failures <- err
					return
				}
				if err := sub.Close(t.Context()); err != nil {
					failures <- err
					return
				}
			}
		})
	}
	for range 8 {
		<-ready
	}
	close(resume)
	require.NoError(t, b.Close(t.Context()))
	wg.Wait()
	close(failures)
	for err := range failures {
		require.NoError(t, err)
	}
}

// TestFlushCapturesAdmissionWatermark verifies later notifications cannot extend a flush.
func TestFlushCapturesAdmissionWatermark(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := testBus(t)
		client := b.Client("owner")
		first, second := make(chan struct{}), make(chan struct{})
		releaseFirst, releaseSecond := make(chan struct{}), make(chan struct{})
		unblockFirst := sync.OnceFunc(func() { close(releaseFirst) })
		unblockSecond := sync.OnceFunc(func() { close(releaseSecond) })
		defer unblockFirst()
		defer unblockSecond()
		sub, err := event.Subscribe[sample](client, event.ListenerOptions{Name: "watermark"}, func(_ context.Context, e sample) error {
			if e.Number == 1 {
				close(first)
				<-releaseFirst
			} else {
				close(second)
				<-releaseSecond
			}
			return nil
		})
		require.NoError(t, err)
		require.NoError(t, client.Publish(t.Context(), sample{1}))
		<-first
		flushed := make(chan error, 1)
		go func() { flushed <- sub.Flush(t.Context()) }()
		synctest.Wait()
		require.NoError(t, client.Publish(t.Context(), sample{2}))
		unblockFirst()
		<-second
		require.NoError(t, <-flushed)
		unblockSecond()
		require.NoError(t, sub.Close(t.Context()))
	})
}

// TestClosingOwnerLeavesOtherObserversAndPublicationAvailable verifies scoped ownership.
func TestClosingOwnerLeavesOtherObserversAndPublicationAvailable(t *testing.T) {
	b := testBus(t)
	var first, second []sample
	_, err := event.Subscribe[sample](b.Client("first"), event.ListenerOptions{Name: "same"}, func(_ context.Context, e sample) error { first = append(first, e); return nil })
	require.NoError(t, err)
	_, err = event.Subscribe[sample](b.Client("second"), event.ListenerOptions{Name: "same"}, func(_ context.Context, e sample) error { second = append(second, e); return nil })
	require.NoError(t, err)
	require.NoError(t, b.CloseOwners(t.Context(), "first"))
	_, err = event.Subscribe[sample](b.Client("first"), event.ListenerOptions{Name: "new"}, func(context.Context, sample) error { return nil })
	require.ErrorIs(t, err, event.ErrClosed)
	require.NoError(t, b.Client("first").Publish(t.Context(), sample{1}))
	require.NoError(t, b.Flush(t.Context()))
	require.Empty(t, first)
	require.Equal(t, []sample{{1}}, second)
}
