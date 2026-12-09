package app

import (
	"context"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/stretchr/testify/require"
)

// TestDispatchAndWorkerEvents verifies queue ownership and execution identity.
func TestDispatchAndWorkerEvents(t *testing.T) {
	a, _ := newMockApp(t, "")
	dispatch := collectEvents[job.DispatchEvent](t, a, "dispatch")
	workers := collectEvents[WorkerEvent](t, a, "workers")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.queue = &workerQueue{stop: cancel}
	require.NoError(t, a.RegisterJob(plainJob{name: "run", handle: func(context.Context) error { return nil }}))
	require.NoError(t, a.Dispatch(ctx, "run", []byte("private"), job.DispatchConfig{}))
	require.NoError(t, a.Worker(ctx, WorkerOptions{QueueName: "default"}))
	require.NoError(t, a.Events().Flush(t.Context()))
	require.Len(t, *dispatch, 2)
	require.Equal(t, event.Completed, (*dispatch)[1].Status)
	require.NotEmpty(t, (*dispatch)[1].MessageID)
	require.Len(t, *workers, 2)
	require.Equal(t, event.Started, (*workers)[0].Status)
	require.Equal(t, event.Completed, (*workers)[1].Status)
}

// TestScheduledExecutionEvents verifies callback outcomes without changing scheduling.
func TestScheduledExecutionEvents(t *testing.T) {
	a, _ := newMockApp(t, "")
	got := collectEvents[scheduler.Event](t, a, "schedule")
	sc, err := scheduler.New()
	require.NoError(t, err)
	a.scheduler = sc
	t.Cleanup(func() { require.NoError(t, sc.Shutdown()) })
	ran := make(chan struct{})
	require.NoError(t, a.Schedule("0 0 1 1 *", func(context.Context) error { close(ran); return nil }, scheduler.JobConfig{Name: "nightly"}))
	sc.Start()
	require.NoError(t, a.ScheduledJobs()[0].RunNow())
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduled callback did not execute")
	}
	require.NoError(t, sc.Shutdown())
	require.NoError(t, a.Events().Flush(t.Context()))
	require.Len(t, *got, 2)
	require.Equal(t, "nightly", (*got)[1].Name)
	require.Equal(t, event.Completed, (*got)[1].Status)
}
