package job

import "time"

// RetryPolicy is optional. A job that doesn't implement it gets
// DefaultRetryPolicy.
type RetryPolicy interface {
	MaxAttempts() int
	Backoff(attempt int) time.Duration
}

// RetryPolicyFor returns j's own RetryPolicy if it implements one,
// otherwise DefaultRetryPolicy.
func RetryPolicyFor(j Job) RetryPolicy {
	if rp, ok := j.(RetryPolicy); ok {
		return rp
	}
	return DefaultRetryPolicy{}
}

// DefaultRetryPolicy allows 5 attempts with a doubling backoff capped
// at 5 minutes: 1s, 2s, 4s, 8s, 16s... Attempts are numbered from 1.
// Its zero value is ready to use, including when embedded in a job.
type DefaultRetryPolicy struct{}

func (DefaultRetryPolicy) MaxAttempts() int { return 5 }

func (DefaultRetryPolicy) Backoff(attempt int) time.Duration {
	if attempt <= 1 {
		return time.Second
	}
	// Clamp before shifting so arbitrarily large attempt numbers cannot overflow.
	if attempt >= 10 {
		return 5 * time.Minute
	}
	return time.Second << uint(attempt-1)
}
