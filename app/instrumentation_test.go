package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/observe"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/stretchr/testify/require"
)

// traceKey locates a deterministic test span identity.
type traceKey struct{}

// traceRecorder owns deterministic operation records for synchronous inspection.
type traceRecorder struct {
	// mu protects concurrent operation admission.
	mu sync.Mutex
	// records stores each admitted scope.
	records []*traceRecord
}

// traceRecord retains only selected production metadata.
type traceRecord struct {
	// op is the immutable start metadata.
	op observe.Operation
	// id identifies this test span.
	id int
	// parent identifies the parent span.
	parent int
	// stages lists confirmed stages in order.
	stages []observe.Stage
	// result records terminal metadata.
	result observe.Result
	// ended counts terminal callbacks.
	ended int
}

// Start assigns a deterministic span identity and records parentage.
func (r *traceRecorder) Start(ctx context.Context, op observe.Operation) (context.Context, observe.Scope) {
	r.mu.Lock()
	defer r.mu.Unlock()
	parent, _ := ctx.Value(traceKey{}).(int)
	record := &traceRecord{op: op, id: len(r.records) + 1, parent: parent}
	r.records = append(r.records, record)
	return context.WithValue(ctx, traceKey{}, record.id), record
}

// Inject serializes the current test span.
func (r *traceRecorder) Inject(ctx context.Context, c map[string]string) {
	if id, ok := ctx.Value(traceKey{}).(int); ok {
		c["traceparent"] = strconv.Itoa(id)
	}
}

// Extract restores the producer test span.
func (r *traceRecorder) Extract(ctx context.Context, c map[string]string) context.Context {
	id, _ := strconv.Atoi(c["traceparent"])
	return context.WithValue(ctx, traceKey{}, id)
}

// Event records a copied scalar stage.
func (r *traceRecord) Event(stage observe.Stage) { r.stages = append(r.stages, stage) }

// End records a copied terminal result.
func (r *traceRecord) End(result observe.Result) { r.result = result; r.ended++ }

// telemetryCommand checks the command context before nested dispatch.
type telemetryCommand struct {
	// run implements application work.
	run func(context.Context) error
}

// Name supplies the registered command name.
func (telemetryCommand) Name() string { return "telemetry" }

// Run invokes the test's command callback.
func (c telemetryCommand) Run(ctx context.Context, _ *cmd.App) (any, error) {
	return "unchanged", c.run(ctx)
}

// TestInstrumentationNestsCommandDispatchAndRetry verifies live contexts and producer parentage.
func TestInstrumentationNestsCommandDispatchAndRetry(t *testing.T) {
	recorder := &traceRecorder{}
	a, _ := newMockApp(t, "", func(o *Options) { o.Instrumentation = recorder })
	require.Same(t, recorder, a.Instrumentation())
	require.Same(t, recorder, a.forPlugin(&fakePlugin{name: "plugin"}).Instrumentation())
	q := &workerQueue{}
	a.queue = q
	attempts := 0
	require.NoError(t, a.RegisterJob(plainJob{name: "run", handle: func(ctx context.Context) error {
		attempts++
		require.NotZero(t, ctx.Value(traceKey{}))
		require.Same(t, recorder, observe.FromContext(ctx))
		if attempts == 1 {
			return errors.New("SECRET handler failure")
		}
		return nil
	}}))
	require.NoError(t, a.RegisterCommand(telemetryCommand{run: func(ctx context.Context) error {
		return a.Dispatch(ctx, "run", []byte("SECRET payload"), job.DispatchConfig{})
	}}))
	result, err := a.RunCommand(t.Context(), hostAppNamespace, "telemetry", "SECRET argument")
	require.NoError(t, err)
	require.Equal(t, "unchanged", result)
	require.Len(t, q.pending, 1)
	first := q.pending[0]
	first.Attempt = 1
	q.pending = nil
	extra := append([]byte(nil), first.Extra...)
	op := WorkerOptions{}
	op.applyDefaults(a)
	require.NoError(t, a.processMessageWithOptions(t.Context(), first, op))
	require.Len(t, q.pending, 1)
	second := q.pending[0]
	second.Attempt = 2
	q.pending = nil
	require.Equal(t, extra, second.Extra, "retry must retain original producer carrier")
	require.NoError(t, a.processMessageWithOptions(t.Context(), second, op))
	require.Len(t, recorder.records, 4)
	command, producer, attempt1, attempt2 := recorder.records[0], recorder.records[1], recorder.records[2], recorder.records[3]
	require.Equal(t, command.id, producer.parent)
	require.Equal(t, producer.id, attempt1.parent)
	require.Equal(t, producer.id, attempt2.parent)
	require.Equal(t, observe.KindProducer, producer.op.Kind)
	require.NotEmpty(t, producer.result.Queue)
	require.Equal(t, observe.KindConsumer, attempt1.op.Kind)
	require.Equal(t, observe.OutcomeError, attempt1.result.Outcome)
	require.Equal(t, "retried", attempt1.stages[len(attempt1.stages)-1].Name)
	require.Equal(t, observe.OutcomeSuccess, attempt2.result.Outcome)
	require.Equal(t, "acked", attempt2.stages[len(attempt2.stages)-1].Name)
	for _, record := range recorder.records {
		require.Equal(t, 1, record.ended)
		require.NotContains(t, fmt.Sprint(record), "SECRET")
	}
}

// TestInstrumentationCoversPreparationAndSettlement verifies failed attempts remain visible.
func TestInstrumentationCoversPreparationAndSettlement(t *testing.T) {
	for _, tc := range []struct {
		name     string
		invalid  bool
		failAck  bool
		encoding queue.PayloadEncoding
		last     string
	}{
		{name: "invalid lease", invalid: true, last: "preparation_failed"},
		{name: "ack failure", failAck: true, last: "settlement_failed"},
		{name: "payload failure", encoding: queue.PayloadEncoding(255), last: "dead_lettered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := &traceRecorder{}
			a, _ := newMockApp(t, "", func(o *Options) { o.Instrumentation = recorder })
			q := &workerQueue{}
			a.queue = q
			if tc.failAck {
				a.queue = &failingAckQueue{q}
			}
			require.NoError(t, a.RegisterJob(plainJob{name: "run", handle: func(context.Context) error { return nil }}))
			msg := &queue.Message{Namespace: hostAppNamespace, JobName: "run", QueueName: "default", VisibilityTimeout: DefaultVisibilityTimeout, PayloadEncoding: tc.encoding}
			if tc.invalid {
				msg.VisibilityTimeout = 0
			}
			op := WorkerOptions{}
			op.applyDefaults(a)
			err := a.processMessageWithOptions(t.Context(), msg, op)
			if tc.invalid {
				require.ErrorIs(t, err, ErrUnknownVisibilityTimeout)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, recorder.records, 1)
			record := recorder.records[0]
			require.Equal(t, 1, record.ended)
			require.Equal(t, observe.OutcomeError, record.result.Outcome)
			require.Equal(t, tc.last, record.stages[len(record.stages)-1].Name)
			for _, stage := range record.stages {
				if stage.Name == "acked" {
					t.Fatal("failed ack was reported successful")
				}
			}
		})
	}
}

// TestQueueCarrierRoundTrip verifies opaque bytes, malformed input and dead-letter redrive history.
func TestQueueCarrierRoundTrip(t *testing.T) {
	recorder := &traceRecorder{}
	parent := context.WithValue(t.Context(), traceKey{}, 42)
	opaque := []byte{0, 255, 'x'}
	extra := injectJobContext(parent, recorder, opaque)
	var envelope propagationEnvelope
	require.NoError(t, json.Unmarshal(extra, &envelope))
	require.Equal(t, opaque, envelope.PreviousExtra)
	require.Equal(t, 42, extractJobContext(t.Context(), recorder, extra).Value(traceKey{}))
	a, _ := newMockApp(t, "")
	a.queue = &workerQueue{}
	msg := &queue.Message{Extra: extra}
	for range 32 {
		previous := append([]byte(nil), msg.Extra...)
		require.NoError(t, a.deadLetter(t.Context(), msg, errors.New("failed")))
		var metadata deadLetterMetadata
		require.NoError(t, json.Unmarshal(msg.Extra, &metadata))
		require.Equal(t, previous, metadata.PreviousExtra)
		require.Equal(t, 42, extractJobContext(t.Context(), recorder, msg.Extra).Value(traceKey{}))
	}
	huge, _ := json.Marshal(propagationEnvelope{Observe: &propagationCarrier{Version: 1, Carrier: map[string]string{"traceparent": strings.Repeat("x", maxPropagationBytes)}}})
	for _, invalid := range [][]byte{nil, []byte("invalid"), []byte(`{"_hypercube_observe":{"version":2,"carrier":{"traceparent":"42"}}}`), huge} {
		ctx := t.Context()
		require.Same(t, ctx, extractJobContext(ctx, recorder, invalid))
	}
	suppressed := event.Suppress(parent)
	require.Equal(t, opaque, injectJobContext(suppressed, recorder, opaque))
}
