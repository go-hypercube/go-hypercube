package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-co-op/gocron/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestScheduledFailureReachesErrorListeners(t *testing.T) {
	s, err := New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Shutdown()) })
	cause := errors.New("callback failed")
	result := make(chan error, 1)
	j, err := s.Schedule("0 0 1 1 *", func(context.Context) error { return cause }, JobConfig{Name: "failure", Namespace: "owner", Options: []gocron.JobOption{gocron.WithEventListeners(
		gocron.AfterJobRuns(func(uuid.UUID, string) { result <- nil }),
		gocron.AfterJobRunsWithError(func(_ uuid.UUID, _ string, err error) { result <- err }),
	)}})
	require.NoError(t, err)
	s.Start()
	require.NoError(t, j.RunNow())
	select {
	case got := <-result:
		require.ErrorIs(t, got, cause)
	case <-time.After(3 * time.Second):
		t.Fatal("missing task result")
	}
}
