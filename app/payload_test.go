package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/stretchr/testify/require"
)

// protectedJob declares a mutable policy to exercise registration snapshots.
type protectedJob struct {
	workerJob
	required bool
}

func (j *protectedJob) RequiresPayloadEncryption() bool { return j.required }

// testProtector uses fixed test-only key material.
func testProtector(t *testing.T, id string) *payload.Protector {
	t.Helper()
	p, err := payload.New(payload.Options{ActiveKeyID: id, Keys: map[string][]byte{id: bytes.Repeat([]byte{7}, 32)}})
	require.NoError(t, err)
	return p
}

func TestPayloadPolicyAndCiphertextOwnership(t *testing.T) {
	a, _ := newMockApp(t, "")
	q := &workerQueue{}
	a.queue = q
	j := &protectedJob{workerJob: workerJob{name: "protected"}, required: true}
	require.ErrorIs(t, a.RegisterJob(j), payload.ErrUnavailable)
	a.payloadProtector = testProtector(t, "test")
	var seen []byte
	j.handle = func(_ context.Context, _ *job.App, b []byte) error { seen = b; b[0] = 'X'; return nil }
	require.NoError(t, a.RegisterJob(j))
	j.required = false
	require.NoError(t, a.Dispatch(t.Context(), j.name, []byte("secret"), job.DispatchConfig{}))
	msg := q.pending[0]
	require.Equal(t, queue.PayloadEncodingEncrypted, msg.PayloadEncoding)
	ciphertext := bytes.Clone(msg.Payload)
	msg.Attempt = 1
	a.processMessage(t.Context(), msg)
	require.Equal(t, []byte("Xecret"), seen)
	require.Equal(t, ciphertext, q.acked[0].Payload)
	require.Error(t, a.RegisterJob(&workerJob{name: "other"}, nil))
	_, ok := a.lookupJob(hostAppNamespace, "other")
	require.False(t, ok)
}

func TestPayloadRejectionsAndUnknownKeyBudget(t *testing.T) {
	for _, encoding := range []queue.PayloadEncoding{queue.PayloadEncodingPlaintext, queue.PayloadEncodingEncrypted, 255} {
		a, _ := newMockApp(t, "")
		q := &workerQueue{}
		a.queue = q
		a.payloadProtector = testProtector(t, "test")
		j := &protectedJob{workerJob: workerJob{name: "protected", handle: func(context.Context, *job.App, []byte) error { t.Fatal("handler invoked"); return nil }}, required: true}
		require.NoError(t, a.RegisterJob(j))
		msg := &queue.Message{ID: "id", QueueName: "default", Namespace: hostAppNamespace, JobName: j.name, Attempt: 1, VisibilityTimeout: time.Minute, PayloadEncoding: encoding}
		a.processMessage(t.Context(), msg)
		require.Len(t, q.dead, 1)
		require.Empty(t, q.acked)
		require.Empty(t, q.retried)
	}
	a, _ := newMockApp(t, "")
	q := &workerQueue{}
	a.queue = q
	a.payloadProtector = testProtector(t, "old")
	j := &protectedJob{workerJob: workerJob{name: "protected", handle: func(context.Context, *job.App, []byte) error { t.Fatal("unknown key invoked handler"); return nil }}, required: true}
	require.NoError(t, a.RegisterJob(j))
	require.NoError(t, a.Dispatch(t.Context(), j.name, []byte("secret"), job.DispatchConfig{}))
	msg := q.pending[0]
	original := bytes.Clone(msg.Payload)
	a.payloadProtector = testProtector(t, "new")
	for attempt := 1; attempt <= 2; attempt++ {
		msg.Attempt = attempt
		a.processMessage(t.Context(), msg)
	}
	require.Len(t, q.retried, 1)
	require.Len(t, q.dead, 1)
	require.Equal(t, original, q.dead[0].Payload)
}

func TestProtectedDiagnostics(t *testing.T) {
	for _, panics := range []bool{false, true} {
		a, _ := newMockApp(t, "")
		var got []JobEvent
		_, subscribeErr := event.Subscribe[JobEvent](a.Events(), event.ListenerOptions{Name: "payload-diagnostics"}, func(_ context.Context, e JobEvent) error { got = append(got, e); return nil })
		require.NoError(t, subscribeErr)
		var logs bytes.Buffer
		a.logger = slog.New(slog.NewTextHandler(&logs, nil))
		q := &workerQueue{}
		a.queue = q
		a.payloadProtector = testProtector(t, "test")
		j := &protectedJob{workerJob: workerJob{name: "secret", handle: func(context.Context, *job.App, []byte) error {
			if panics {
				panic("SECRET_MARKER")
			}
			return job.Permanent(errors.New("SECRET_MARKER"))
		}}, required: true}
		require.NoError(t, a.RegisterJob(j))
		require.NoError(t, a.Dispatch(t.Context(), j.name, nil, job.DispatchConfig{}))
		msg := q.pending[0]
		msg.Attempt = 2
		a.processMessage(t.Context(), msg)
		require.Len(t, q.dead, 1)
		require.NoError(t, a.Shutdown(context.Background()))
		for _, e := range got {
			require.NotContains(t, e.Error, "SECRET_MARKER")
		}
		require.NotContains(t, logs.String(), "SECRET_MARKER")
		require.NotContains(t, string(q.dead[0].Extra), "SECRET_MARKER")
	}
}

// budgetJob allows deterministic unknown-key limit and delay assertions.
type budgetJob struct {
	protectedJob
	attempts int
	backoff  time.Duration
}

func (j *budgetJob) MaxAttempts() int          { return j.attempts }
func (j *budgetJob) Backoff(int) time.Duration { return j.backoff }
func TestUnknownKeyLimitsAndBackoff(t *testing.T) {
	for _, tc := range []struct {
		attempts, limit int
		backoff, want   time.Duration
	}{{0, 1, 0, time.Second}, {2, 2, 0, time.Second}, {100, 5, time.Hour, 5 * time.Minute}} {
		a, _ := newMockApp(t, "")
		q := &workerQueue{}
		a.queue = q
		a.payloadProtector = testProtector(t, "old")
		j := &budgetJob{protectedJob: protectedJob{workerJob: workerJob{name: "budget", handle: func(context.Context, *job.App, []byte) error { t.Fatal("unexpected handler"); return nil }}, required: true}, attempts: tc.attempts, backoff: tc.backoff}
		require.NoError(t, a.RegisterJob(j))
		require.NoError(t, a.Dispatch(t.Context(), "budget", nil, job.DispatchConfig{}))
		msg := q.pending[0]
		a.payloadProtector = testProtector(t, "new")
		for n := 1; n <= tc.limit; n++ {
			msg.Attempt = n
			a.processMessage(t.Context(), msg)
			if n < tc.limit {
				require.Equal(t, tc.want, msg.Delay)
			}
		}
		require.Len(t, q.retried, tc.limit-1)
		require.Len(t, q.dead, 1)
		require.Empty(t, q.acked)
	}
}

func TestGlobalPolicyAndRegistrationIdentity(t *testing.T) {
	a, _ := newMockApp(t, "")
	p, err := payload.New(payload.Options{RequireAll: true, ActiveKeyID: "test", Keys: map[string][]byte{"test": bytes.Repeat([]byte{7}, 32)}})
	require.NoError(t, err)
	a.payloadProtector = p
	q := &dispatchQueue{}
	a.queue = q
	j := &workerJob{name: "original"}
	require.NoError(t, a.RegisterJob(j))
	j.name = "changed"
	require.NoError(t, a.Dispatch(t.Context(), "original", nil, job.DispatchConfig{}))
	require.Equal(t, queue.PayloadEncodingEncrypted, q.messages[0].PayloadEncoding)
	require.Error(t, a.Dispatch(t.Context(), "changed", nil, job.DispatchConfig{}))
	require.Len(t, q.messages, 1)
}
