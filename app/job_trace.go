package app

import (
	"context"
	"time"

	"github.com/go-hypercube/go-hypercube/internal/jobcontext"

	"github.com/go-hypercube/go-hypercube/observe"
)

// maxPropagationBytes bounds stored propagation.
const maxPropagationBytes = jobcontext.MaxPropagationBytes

// propagationEnvelope preserves the existing envelope shape.
type propagationEnvelope = jobcontext.Envelope

// propagationCarrier preserves the internal carrier name used by delivery metadata.
type propagationCarrier = jobcontext.Carrier

// injectJobContext stores bounded producer propagation.
func injectJobContext(ctx context.Context, i observe.Instrumentation, extra []byte) []byte {
	return jobcontext.Inject(ctx, i, extra)
}

// extractJobContext extracts bounded producer propagation.
func extractJobContext(ctx context.Context, i observe.Instrumentation, extra []byte) context.Context {
	return jobcontext.Extract(ctx, i, extra)
}

// readJobCarrier reads bounded propagation metadata.
func readJobCarrier(extra []byte) *propagationCarrier { return jobcontext.Read(extra) }

// deliveryObservation owns the production scope through preparation and settlement.
type deliveryObservation struct {
	// scope receives value-only stages and the terminal result.
	scope observe.Scope
	// result preserves handler or settlement failure even when the worker returns nil.
	result observe.Result
}

// stage records a classified stage and retains a failed operation outcome.
func (d *deliveryObservation) stage(name string, err error, elapsed ...time.Duration) {
	outcome, class := observe.OutcomeSuccess, observe.Classify(err)
	if err != nil {
		outcome = observe.OutcomeError
		d.result = observe.Result{Outcome: outcome, ErrorClass: class}
	}
	var duration time.Duration
	if len(elapsed) > 0 {
		duration = elapsed[0]
	}
	d.scope.Event(observe.Stage{Name: name, Outcome: outcome, ErrorClass: class, Duration: duration})
}
