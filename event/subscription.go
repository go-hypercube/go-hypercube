package event

import (
	"context"
	"reflect"
	"time"
)

// Statistics is a consistent snapshot of one subscription's delivery counters.
type Statistics struct {
	// Accepted counts notifications admitted to the buffer.
	Accepted uint64
	// Delivered counts completed callback invocations, including failures.
	Delivered uint64
	// Dropped counts overflow and notifications discarded during canceled shutdown.
	Dropped uint64
	// Errors counts callbacks returning errors.
	Errors uint64
	// Panics counts recovered callback panics.
	Panics uint64
	// Timeouts counts callbacks whose invocation exceeded its timeout.
	Timeouts uint64
}

// notification retains context values only while a bounded queue or callback owns it.
type notification struct {
	// ctx preserves immutable publisher context values independently of cancellation.
	ctx context.Context
	// envelope carries owned publication metadata and the immutable payload.
	envelope Envelope
}

// Subscription owns one serial callback worker. Callbacks must honor cancellation
// and must not flush or close their own subscription from inside a callback.
type Subscription struct {
	// bus owns registration, admission and accounting synchronization.
	bus *Bus
	// source identifies the subscription owner rather than its publisher filter.
	source string
	// name identifies this subscription in diagnostics and registration.
	name string
	// kind is nil for observe-all or the exact concrete payload type.
	kind reflect.Type
	// timeout bounds each callback cooperatively.
	timeout time.Duration
	// handler processes a single notification outside bus locks.
	handler func(context.Context, Envelope) error
	// pending is closed under the bus lock after admission stops.
	pending chan notification
	// ctx is canceled if shutdown exhausts its wait budget.
	ctx context.Context
	// cancel interrupts cooperative callbacks and discards the remaining queue.
	cancel context.CancelFunc
	// done closes only after this worker exits.
	done chan struct{}
	// changed wakes flush waiters after delivery accounting advances.
	changed chan struct{}
	// closing prevents further admission and repeated channel closure.
	closing bool
	// processed counts accepted notifications delivered or discarded in FIFO order.
	processed uint64
	// stats contains counters protected by the bus lock.
	stats Statistics
}

// Stats returns counters that remain available after the subscription closes.
func (s *Subscription) Stats() Statistics { s.bus.mu.Lock(); defer s.bus.mu.Unlock(); return s.stats }

// run delivers notifications until the closed queue is drained or shutdown cancels it.
func (s *Subscription) run() {
	defer func() {
		s.cancel()
		s.bus.mu.Lock()
		delete(s.bus.listeners, s)
		close(s.done)
		close(s.changed)
		s.bus.mu.Unlock()
	}()
	var reported uint64
	var lastReport time.Time
	for n := range s.pending {
		if s.ctx.Err() != nil {
			s.account(false, nil, nil, false)
		} else {
			panicked, expired, err := s.invoke(n)
			s.account(true, err, panicked, expired)
			if err != nil || panicked != nil || expired {
				s.bus.options.Logger.ErrorContext(Suppress(context.Background()), "event listener failed", "owner", s.source, "listener", s.name, "source", n.envelope.Source, "type", reflect.TypeOf(n.envelope.Data).String(), "error", err, "panic", panicked, "timeout", expired)
			}
		}
		count := s.Stats().Dropped
		if count > reported && time.Since(lastReport) >= time.Second {
			s.reportDrops(count - reported)
			reported, lastReport = count, time.Now()
		}
	}
	if count := s.Stats().Dropped; count > reported {
		s.reportDrops(count - reported)
	}
}

// invoke bounds callback context and recovers only observer panics.
func (s *Subscription) invoke(n notification) (panicked any, expired bool, err error) {
	ctx, cancel := context.WithTimeout(n.ctx, s.timeout)
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() {
		panicked = recover()
		expired = ctx.Err() == context.DeadlineExceeded
		stop()
		cancel()
	}()
	err = s.handler(ctx, n.envelope)
	return
}

// account completes one FIFO position and wakes flush waiters.
func (s *Subscription) account(delivered bool, err error, panicked any, expired bool) {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	s.processed++
	if delivered {
		s.stats.Delivered++
		s.bus.total.Delivered++
	} else {
		s.stats.Dropped++
		s.bus.total.Dropped++
	}
	if err != nil {
		s.stats.Errors++
		s.bus.total.Errors++
	}
	if panicked != nil {
		s.stats.Panics++
		s.bus.total.Panics++
	}
	if expired {
		s.stats.Timeouts++
		s.bus.total.Timeouts++
	}
	close(s.changed)
	s.changed = make(chan struct{})
}

// reportDrops logs aggregate losses from the worker, never the publication path.
func (s *Subscription) reportDrops(count uint64) {
	s.bus.options.Logger.WarnContext(Suppress(context.Background()), "event listener notifications dropped", "owner", s.source, "listener", s.name, "count", count)
}

// Flush waits for the notifications accepted before this call, without closing admission.
func (s *Subscription) Flush(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.bus.options.ShutdownTimeout)
	defer cancel()
	s.bus.mu.Lock()
	target := s.stats.Accepted
	s.bus.mu.Unlock()
	return s.flush(ctx, target)
}

// flush waits for one captured admission watermark.
func (s *Subscription) flush(ctx context.Context, target uint64) error {
	for {
		s.bus.mu.Lock()
		finished, changed := s.processed >= target, s.changed
		s.bus.mu.Unlock()
		if finished {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// closeLocked detaches ingress while retaining the worker for joining.
func (s *Subscription) closeLocked() {
	if !s.closing {
		s.closing = true
		close(s.pending)
	}
}

// Close stops ingress and drains accepted notifications within the supplied budget.
// If the budget expires it cancels the callback and discards queued notifications.
// A callback ignoring cancellation can outlive an unsuccessful Close.
func (s *Subscription) Close(ctx context.Context) error {
	s.bus.mu.Lock()
	s.closeLocked()
	s.bus.mu.Unlock()
	return s.bus.join(ctx, []*Subscription{s})
}
