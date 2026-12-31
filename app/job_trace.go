package app

import (
	"context"
	"encoding/json"
	"time"

	"github.com/go-hypercube/go-hypercube/observe"
)

// maxPropagationBytes caps serialized propagation metadata per queued message.
const maxPropagationBytes = 4 * 1024

// propagationEnvelope reserves a versioned field while retaining opaque Extra bytes.
type propagationEnvelope struct {
	// Observe contains only distributed propagation metadata.
	Observe *propagationCarrier `json:"_hypercube_observe,omitempty"`
	// PreviousExtra preserves the original byte sequence, including non-JSON data.
	PreviousExtra []byte `json:"previous_extra,omitempty"`
}

// propagationCarrier identifies the envelope format and its bounded text carrier.
type propagationCarrier struct {
	// Version selects the supported carrier schema.
	Version int `json:"version"`
	// Carrier contains observer-owned propagation fields.
	Carrier map[string]string `json:"carrier"`
}

// injectJobContext stores a producer carrier without mutating existing metadata.
func injectJobContext(ctx context.Context, i observe.Instrumentation, extra []byte) []byte {
	carrier := map[string]string{}
	observe.Inject(ctx, i, carrier)
	if len(carrier) == 0 {
		return extra
	}
	encoded, err := json.Marshal(carrier)
	if err != nil || len(encoded) > maxPropagationBytes {
		return extra
	}
	encoded, err = json.Marshal(propagationEnvelope{Observe: &propagationCarrier{Version: 1, Carrier: carrier}, PreviousExtra: extra})
	if err != nil {
		return extra
	}
	return encoded
}

// extractJobContext follows bounded dead-letter wrappers without modifying Extra.
// Redrive retains Extra, so every attempt remains a child of the original producer.
func extractJobContext(ctx context.Context, i observe.Instrumentation, extra []byte) context.Context {
	if i == nil {
		return ctx
	}
	if carrier := readJobCarrier(extra); carrier != nil {
		return observe.Extract(ctx, i, carrier.Carrier)
	}
	return ctx
}

// readJobCarrier finds a validated carrier through legacy dead-letter wrappers.
func readJobCarrier(extra []byte) *propagationCarrier {
	for range 16 {
		if len(extra) == 0 {
			return nil
		}
		// Read the top-level carrier without decoding or copying unrelated opaque history.
		var top struct {
			Observe json.RawMessage `json:"_hypercube_observe"`
		}
		if json.Unmarshal(extra, &top) != nil {
			return nil
		}
		if len(top.Observe) > 0 {
			if len(top.Observe) > maxPropagationBytes+128 {
				return nil
			}
			var propagation propagationCarrier
			if json.Unmarshal(top.Observe, &propagation) != nil {
				return nil
			}
			encoded, err := json.Marshal(propagation.Carrier)
			if propagation.Version != 1 || err != nil || len(encoded) > maxPropagationBytes {
				return nil
			}
			return &propagation
		}
		// Only legacy traversal decodes previous_extra; bound that allocation separately.
		if len(extra) > 1<<20 {
			return nil
		}
		var envelope propagationEnvelope
		if json.Unmarshal(extra, &envelope) != nil {
			return nil
		}
		extra = envelope.PreviousExtra
	}

	return nil
}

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
