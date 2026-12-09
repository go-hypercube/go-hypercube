package scheduler

import (
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/google/uuid"
)

// Event observes a scheduled callback invoked through framework scheduling APIs.
type Event struct {
	// Operation identifies this callback invocation and its outcome.
	event.Operation
	// Namespace identifies the schedule owner.
	Namespace string
	// Name is the schedule's registered name.
	Name string
	// ScheduleID identifies the schedule across repeated callback invocations.
	ScheduleID uuid.UUID
}
