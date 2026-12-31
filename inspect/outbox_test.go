package inspect

import (
	"testing"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/outbox"
	"github.com/stretchr/testify/require"
)

// TestOutboxAdapter preserves safe stage and message correlation without serialization.
func TestOutboxAdapter(t *testing.T) {
	n := outbox.Notification{Operation: event.Operation{ID: "attempt", Action: "relay", Status: event.Failed, Error: "unknown_key"}, Phase: "blocked", MessageID: "message", Scope: "orders", Attempt: 2, Reason: "unknown_key"}
	o := builtin(event.Envelope{Data: n})
	require.Equal(t, "outbox", o.Category)
	require.Equal(t, "blocked", o.Phase)
	require.Equal(t, "message", o.MessageID)
	require.Equal(t, "attempt", o.ID)
	require.Equal(t, "unknown_key", o.Error)
	require.NotContains(t, o.Data, "payload")
	require.NotContains(t, o.Data, "intent")
}
