package event

import "time"

// Status identifies an observed operation's progress or terminal outcome.
type Status string

// Operation statuses distinguish execution from its final outcome.
const (
	Started   Status = "started"
	Completed Status = "completed"
	Failed    Status = "failed"
	Skipped   Status = "skipped"
)

// Operation carries immutable metadata shared by framework action notifications.
type Operation struct {
	// ID connects the start and outcome of one invocation.
	ID string
	// Action identifies the invoked framework operation.
	Action string
	// Status distinguishes start, completion, failure and intentional skipping.
	Status Status
	// Duration measures execution until this notification; zero for a start.
	Duration time.Duration
	// Stack is available panic stack information, requiring redaction before retention.
	Stack string
	// Error is a detached failure description, empty for successful operations.
	Error string
}
