package job_test

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/job"
	"github.com/stretchr/testify/require"
)

type retryTestJob struct{}

func (retryTestJob) Name() string                                   { return "retry" }
func (retryTestJob) Handle(context.Context, *job.App, []byte) error { return nil }

type embeddedRetryJob struct {
	retryTestJob
	job.DefaultRetryPolicy
}

func TestDefaultRetryPolicyZeroValueAndEmbedding(t *testing.T) {
	for _, policy := range []job.RetryPolicy{
		job.DefaultRetryPolicy{}, job.RetryPolicyFor(retryTestJob{}), job.RetryPolicyFor(embeddedRetryJob{}),
	} {
		require.Equal(t, 5, policy.MaxAttempts())
		for _, tc := range []struct {
			attempt int
			want    time.Duration
		}{
			{-1, time.Second},
			{0, time.Second},
			{1, time.Second},
			{2, 2 * time.Second},
			{3, 4 * time.Second},
			{4, 8 * time.Second},
			{9, 256 * time.Second},
			{10, 5 * time.Minute},
			{math.MaxInt, 5 * time.Minute},
		} {
			require.Equal(t, tc.want, policy.Backoff(tc.attempt), "attempt %d", tc.attempt)
		}
	}
}
