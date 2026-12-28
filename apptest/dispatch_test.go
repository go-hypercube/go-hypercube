package apptest_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/apptest"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/queue"
	"github.com/stretchr/testify/require"
)

// TestDispatchPreservesValidationNamespacesAndPayloads catches recorder shortcuts around real dispatch.
func TestDispatchPreservesValidationNamespacesAndPayloads(t *testing.T) {
	for range 3 {
		t.Run("isolated", func(t *testing.T) {
			t.Parallel()
			protector, err := payload.New(payload.Options{ActiveKeyID: "test", Keys: map[string][]byte{"test": bytes.Repeat([]byte{7}, 32)}})
			require.NoError(t, err)
			h := apptest.New(t, apptest.Options{App: app.Options{JobPayloadEncryption: protector}})
			j := &unexecutedJob{t: t}
			require.NoError(t, h.App.RegisterJob(j))
			p := &dispatchPlugin{job: j}
			require.NoError(t, h.App.UsePlugin(p))
			require.NoError(t, h.Start(t.Context()))
			require.ErrorIs(t, h.App.Dispatch(t.Context(), "missing", nil, job.DispatchConfig{}), job.ErrDispatchUnavailable)
			require.ErrorIs(t, h.App.Dispatch(t.Context(), "same", nil, job.DispatchConfig{Delay: -1}), queue.ErrInvalidArgument)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			require.ErrorIs(t, h.App.Dispatch(ctx, "same", nil, job.DispatchConfig{}), context.Canceled)
			require.Empty(t, h.Jobs.Dispatches())
			require.NoError(t, h.App.Dispatch(t.Context(), "same", []byte("host secret"), job.DispatchConfig{Delay: time.Minute, VisibilityTimeout: 3 * time.Minute}))
			require.NoError(t, p.scope.Dispatch(t.Context(), "same", []byte("plugin secret"), job.DispatchConfig{}))
			require.True(t, h.Jobs.AssertDispatchCount(t, "owner", "same", 1))
			require.True(t, h.Jobs.AssertDispatchCount(t, "plugin", "same", 1))
			records := h.Jobs.Dispatches()
			require.Len(t, records, 2)
			require.Equal(t, "special", records[0].Message.QueueName)
			require.Equal(t, time.Minute, records[0].Message.Delay)
			require.Equal(t, 3*time.Minute, records[0].Message.VisibilityTimeout)
			require.Equal(t, queue.PayloadEncodingEncrypted, records[0].Message.PayloadEncoding)
			require.NotContains(t, string(records[0].Message.Payload), "host secret")
			require.Equal(t, 2*time.Minute, records[1].Message.VisibilityTimeout)
		})
	}
}

// unexecutedJob supplies routing and encryption declarations while rejecting execution.
type unexecutedJob struct {
	// t owns any accidental handler invocation.
	t *testing.T
}

// Name deliberately collides across host, plugin, and parallel harnesses.
func (*unexecutedJob) Name() string { return "same" }

// QueueName exercises nondefault queue routing.
func (*unexecutedJob) QueueName() string { return "special" }

// RequiresPayloadEncryption exercises real protected payload construction.
func (*unexecutedJob) RequiresPayloadEncryption() bool { return true }

// Handle fails if dispatch inadvertently starts a worker.
func (j *unexecutedJob) Handle(context.Context, *job.App, []byte) error {
	j.t.Error("recording dispatched a handler")
	return nil
}

// dispatchPlugin exposes real scoped dispatch after registration.
type dispatchPlugin struct {
	// job is registered in the plugin namespace.
	job job.Job
	// scope retains the public plugin execution scope.
	scope *plugin.App
}

// Name selects the namespace used by dispatch assertions.
func (*dispatchPlugin) Name() string { return "plugin" }

// Version supplies a valid version.
func (*dispatchPlugin) Version() string { return "v0.0.1" }

// Dependencies declares no plugin prerequisites.
func (*dispatchPlugin) Dependencies() []plugin.DependencyDesc { return nil }

// Register supplies the plugin job and captures the execution scope.
func (p *dispatchPlugin) Register(_ context.Context, a *plugin.App) (*plugin.Registration, error) {
	p.scope = a
	return &plugin.Registration{Jobs: []job.Job{p.job}}, nil
}

// Boot leaves dispatch under the test's explicit control.
func (*dispatchPlugin) Boot(context.Context, *plugin.App) error { return nil }
