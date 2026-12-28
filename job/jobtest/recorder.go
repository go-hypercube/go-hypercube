// Package jobtest records real queue submissions without running job handlers.
package jobtest

import (
	"bytes"
	"context"
	"errors"
	"sync"

	"github.com/go-hypercube/go-hypercube/queue"
	memoryqueue "github.com/go-hypercube/hypercube-queue-memory"
)

// Dispatch is a detached snapshot of one attempted queue submission.
type Dispatch struct {
	// Message includes the assigned ID and copied payload and extra data; nil records a nil input.
	// DriverData is always discarded because it belongs to the queue driver.
	Message *queue.Message
	// Error is nil only for a confirmed submission. A batch-wide error leaves the outcome uncertain.
	Error error
}

// Recorder wraps a fresh memory queue and records Push outcomes. It is safe for
// concurrent use and must be constructed with NewRecorder. Ordinary dispatch
// never executes a handler; tests can explicitly pop messages or start workers.
type Recorder struct {
	// Queue supplies real delivery, settlement, statistics, and visibility behavior.
	// Call Push on Recorder to retain submission history.
	*memoryqueue.Queue
	// mu protects history independently of the queue's own synchronization.
	mu sync.Mutex
	// history contains attempted submissions in completion order, preserving batch order.
	history []Dispatch
}

// NewRecorder returns an isolated recorder with an empty memory queue.
func NewRecorder() *Recorder { return &Recorder{Queue: memoryqueue.New()} }

// Push delegates to the memory queue and records each item, including failures.
// A batch-wide error marks every item uncertain; only nil item errors count as successes.
func (r *Recorder) Push(ctx context.Context, msgs ...*queue.Message) error {
	err := r.Queue.Push(ctx, msgs...)
	outcomes := make([]Dispatch, len(msgs))
	var batch *queue.BatchError
	isBatch := errors.As(err, &batch)
	for i, msg := range msgs {
		outcomes[i] = Dispatch{Message: cloneMessage(msg)}
		if !isBatch {
			outcomes[i].Error = err
		}
	}
	if isBatch {
		for _, failed := range batch.Failed {
			outcomes[failed.Index].Error = failed.Err
		}
	}
	r.mu.Lock()
	r.history = append(r.history, outcomes...)
	r.mu.Unlock()
	return err
}

// Dispatches returns independent message snapshots of all attempts since Reset.
// Error values retain their original identity for errors.Is and errors.As.
func (r *Recorder) Dispatches() []Dispatch {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]Dispatch(nil), r.history...)
	for i := range out {
		out[i].Message = cloneMessage(out[i].Message)
	}
	return out
}

// Reset clears recorded history without changing queued or in-flight work.
func (r *Recorder) Reset() { r.mu.Lock(); defer r.mu.Unlock(); r.history = nil }

// assertionT is the minimal test reporter accepted by nonfatal assertions.
type assertionT interface {
	// Helper marks an assertion as a helper frame.
	Helper()
	// Errorf reports a failed assertion.
	Errorf(string, ...any)
}

// AssertDispatchCount checks confirmed submissions for an exact namespace and job name.
func (r *Recorder) AssertDispatchCount(t assertionT, namespace, name string, want int) bool {
	t.Helper()
	count := 0
	for _, d := range r.Dispatches() {
		if d.Error == nil && d.Message != nil && d.Message.Namespace == namespace && d.Message.JobName == name {
			count++
		}
	}
	if count != want {
		t.Errorf("dispatch count for %q/%q = %d, want %d", namespace, name, count, want)
		return false
	}
	return true
}

// AssertTotalDispatchCount checks confirmed submissions across all namespaces and jobs.
func (r *Recorder) AssertTotalDispatchCount(t assertionT, want int) bool {
	t.Helper()
	count := 0
	for _, d := range r.Dispatches() {
		if d.Error == nil && d.Message != nil {
			count++
		}
	}
	if count != want {
		t.Errorf("total dispatch count = %d, want %d", count, want)
		return false
	}
	return true
}

// cloneMessage detaches mutable submission data and discards driver-private state.
func cloneMessage(msg *queue.Message) *queue.Message {
	if msg == nil {
		return nil
	}
	cloned := *msg
	cloned.Payload = bytes.Clone(msg.Payload)
	cloned.Extra = bytes.Clone(msg.Extra)
	cloned.DriverData = nil
	return &cloned
}
