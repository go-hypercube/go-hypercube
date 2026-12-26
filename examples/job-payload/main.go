// Package jobpayload demonstrates persistent configuration and protected jobs.
package jobpayload

import (
	"context"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/config"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/queue"
)

// protectedJob requires pre-persistence protection through framework dispatch.
type protectedJob struct{}

// Name identifies the handler registration.
func (protectedJob) Name() string { return "protected" }

// RequiresPayloadEncryption declares the registration-time policy.
func (protectedJob) RequiresPayloadEncryption() bool { return true }

// Handle receives an owned plaintext buffer; production handlers must be idempotent.
func (protectedJob) Handle(_ context.Context, _ *job.App, _ []byte) error { return nil }

// RegisterAndDispatch demonstrates the shared app dispatch path with an application
// constructed using app.Options{JobPayloadEncryption: protector}.
func RegisterAndDispatch(ctx context.Context, a *app.App, data []byte) error {
	if err := a.RegisterJob(protectedJob{}); err != nil {
		return err
	}
	return a.Dispatch(ctx, "protected", data, job.DispatchConfig{})
}

// RestoreAndRedrive is used after restoring all required persistent keys and
// restarting workers with the reconstructed protector. Redrive retains ciphertext.
func RestoreAndRedrive(ctx context.Context, c config.Config, q queue.RedriveProvider) error {
	protector, err := payload.FromConfig(c)
	if err != nil {
		return err
	}
	if !protector.Enabled() {
		return payload.ErrUnavailable
	}
	_, err = q.Redrive(ctx, "default", 100)
	return err
}

// FromEnvironment validates keys loaded from externally provisioned persistent
// configuration. Never generate ephemeral startup keys or log decrypted payloads.
func FromEnvironment() (*payload.Protector, error) {
	c, err := config.NewEnvConfig("")
	if err != nil {
		return nil, err
	}
	protector, err := payload.FromConfig(c)
	if err != nil {
		return nil, err
	}
	if !protector.Enabled() {
		return nil, payload.ErrUnavailable
	}
	return protector, nil
}
