package inspect

import (
	"fmt"
	"reflect"
	"strconv"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/go-hypercube/go-hypercube/outbox"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/go-hypercube/go-hypercube/seeder"
	"github.com/go-hypercube/go-hypercube/web"
)

// operationObservation translates a framework action without automatic object serialization.
func operationObservation(op event.Operation, category, title string) Observation {
	return Observation{ID: op.ID, Category: category, Title: title, Status: string(op.Status), Duration: op.Duration, Error: op.Error, Data: map[string]string{"stack": op.Stack}}
}

// builtin exposes known safe framework fields; unknown events expose type and source only.
func builtin(e event.Envelope) Observation {
	switch v := e.Data.(type) {
	case web.ViewEvent:
		return operationObservation(v.Operation, "views", v.Name)
	case web.RequestEvent:
		o := operationObservation(v.Operation, "requests", v.Method+" "+v.Path)
		o.Truncated = v.Truncated
		o.Data = map[string]string{"method": v.Method, "route": v.Route, "status": strconv.Itoa(v.Status), "request_id": v.RequestID, "stack": v.Stack}
		for k, value := range map[string]string{"request_headers": v.RequestHeaders, "response_headers": v.ResponseHeaders, "request_body": v.RequestBody, "response_body": v.ResponseBody} {
			if value != "" {
				o.Data[k] = value
			}
		}
		return o
	case app.LifecycleEvent:
		return operationObservation(v.Operation, "framework", v.Action)
	case plugin.LifecycleEvent:
		return operationObservation(v.Operation, "framework", v.Name+" "+v.Action)
	case cmd.Event:
		return operationObservation(v.Operation, "commands", v.Namespace+" "+v.Name)
	case scheduler.Event:
		return operationObservation(v.Operation, "schedule", v.Namespace+" "+v.Name)
	case seeder.Event:
		return operationObservation(v.Operation, "seeders", v.Namespace+" "+v.Name)
	case migration.Event:
		return operationObservation(v.Operation, "migrations", v.Namespace+" "+v.Name)
	case migration.BatchEvent:
		return operationObservation(v.Operation, "migrations", v.Action)
	case app.WorkerEvent:
		return operationObservation(v.Operation, "framework", "worker "+v.QueueName)
	case app.WorkerErrorEvent:
		return Observation{Category: "errors", Title: "worker " + v.QueueName, Status: "failed", Error: v.Error}
	case outbox.Notification:
		o := operationObservation(v.Operation, "outbox", v.Action)
		o.MessageID = v.MessageID
		o.Phase = v.Phase
		o.Data = map[string]string{"scope": v.Scope, "attempt": strconv.FormatInt(v.Attempt, 10), "reason": v.Reason, "queue": v.QueueName, "namespace": v.Namespace, "job": v.JobName, "retry_delay": v.RetryDelay.String()}
		return o
	case job.DispatchEvent:
		o := operationObservation(v.Operation, "jobs", "dispatch "+v.Namespace+" "+v.JobName)
		o.MessageID = v.MessageID
		o.Data = map[string]string{"queue": v.QueueName}
		return o
	case app.JobEvent:
		return Observation{ID: v.ID, Category: "jobs", Title: v.Namespace + " " + v.JobName, Status: string(v.Kind), Time: v.Time, Duration: v.Duration, MessageID: v.MessageID, Error: v.Error, Data: map[string]string{"queue": v.QueueName, "attempt": strconv.Itoa(v.Attempt), "settlement": v.Operation.String(), "stack": v.Stack}}
	default:
		return Observation{Category: "events", Instant: true, Title: fmt.Sprint(reflect.TypeOf(e.Data)), Status: "completed"}
	}
}
