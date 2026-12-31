// Package jobcontext shares bounded job propagation without exposing message contents.
package jobcontext

import (
	"context"
	"encoding/json"

	"github.com/go-hypercube/go-hypercube/observe"
)

// MaxPropagationBytes caps serialized propagation metadata per queued message.
const MaxPropagationBytes = 4 * 1024

// envelope reserves a versioned field while retaining opaque Extra bytes.
type Envelope struct {
	// Observe contains only distributed propagation metadata.
	Observe *Carrier `json:"_hypercube_observe,omitempty"`
	// PreviousExtra preserves the original byte sequence, including non-JSON data.
	PreviousExtra []byte `json:"previous_extra,omitempty"`
}

// Carrier identifies the envelope format and its bounded text carrier.
type Carrier struct {
	// Version selects the supported carrier schema.
	Version int `json:"version"`
	// Carrier contains observer-owned propagation fields.
	Carrier map[string]string `json:"carrier"`
}

// Inject stores a producer carrier without mutating existing metadata.
func Inject(ctx context.Context, i observe.Instrumentation, extra []byte) []byte {
	carrier := map[string]string{}
	observe.Inject(ctx, i, carrier)
	if len(carrier) == 0 {
		return extra
	}
	encoded, err := json.Marshal(carrier)
	if err != nil || len(encoded) > MaxPropagationBytes {
		return extra
	}
	encoded, err = json.Marshal(Envelope{Observe: &Carrier{Version: 1, Carrier: carrier}, PreviousExtra: extra})
	if err != nil {
		return extra
	}
	return encoded
}

// Extract follows bounded dead-letter wrappers without modifying Extra.
// Redrive retains Extra, so every attempt remains a child of the original producer.
func Extract(ctx context.Context, i observe.Instrumentation, extra []byte) context.Context {
	if i == nil {
		return ctx
	}
	if carrier := Read(extra); carrier != nil {
		return observe.Extract(ctx, i, carrier.Carrier)
	}
	return ctx
}

// Read finds a validated carrier through legacy dead-letter wrappers.
func Read(extra []byte) *Carrier {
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
			if len(top.Observe) > MaxPropagationBytes+128 {
				return nil
			}
			var propagation Carrier
			if json.Unmarshal(top.Observe, &propagation) != nil {
				return nil
			}
			encoded, err := json.Marshal(propagation.Carrier)
			if propagation.Version != 1 || err != nil || len(encoded) > MaxPropagationBytes {
				return nil
			}
			return &propagation
		}
		// Only legacy traversal decodes previous_extra; bound that allocation separately.
		if len(extra) > 1<<20 {
			return nil
		}
		var envelope Envelope
		if json.Unmarshal(extra, &envelope) != nil {
			return nil
		}
		extra = envelope.PreviousExtra
	}

	return nil
}
