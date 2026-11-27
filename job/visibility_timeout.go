package job

import "time"

// VisibilityTimeout is an OPTIONAL interface a Job may implement to
// declare how long a single attempt of that job may run before the
// message becomes eligible for redelivery (see the at-least-once
// guarantee in the queue package).
//
// A visibility timeout can be set at two levels, resolved at
// dispatch in this order:
//
//  1. Per-dispatch override DispatchConfig.VisibilityTimeout.
//     Wins non-zero. Use for one-off calls where the caller
//     knows this particular message needs a different window.
//  2. Per-job declaration: implement this interface on the Job.
//     Use for the job's normal, every-time bound.
//
// If neither is set (zero everywhere), the framework stamps its default
// visibility timeout.
//
// Jobs that need a different initial visibility window
// (bulk exports, slow API calls) SHOULD implement this interface so
// the bound travels with the job registration rather than being
// repeated at every dispatch site.
//
// The declared value must cover the full attempt: worst-case handler
// runtime plus settlement latency, unless the handler explicitly renews through
// App.ExtendVisibility. Expiry may allow redelivery while the handler is still
// running on drivers with visibility deadlines. The app reserves settlement time
// and cancels execution before its estimated lease expiry; handlers must honor
// cancellation. Renewal does not move WorkerOptions.JobTimeout's overall cap.
//
// This is a declaration by the JOB, resolved at dispatch and stamped
// onto queue.Message.VisibilityTimeout. The queue driver never
// inspects job — it only sees the message field.
type VisibilityTimeout interface {
	VisibilityTimeout() time.Duration
}

// VisibilityTimeoutFor returns the visibility timeout declared by j,
// or zero if j does not VisibilityTimeout.
func VisibilityTimeoutFor(j Job) time.Duration {
	if vt, ok := j.(VisibilityTimeout); ok {
		return vt.VisibilityTimeout()
	}
	return 0
}
