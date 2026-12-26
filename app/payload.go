package app

import (
	"context"

	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/queue"
)

// payloadMetadata extracts authenticated identity without delivery state.
func payloadMetadata(msg *queue.Message) payload.Metadata {
	return payload.Metadata{MessageID: msg.ID, QueueName: msg.QueueName, Namespace: msg.Namespace, JobName: msg.JobName}
}

// preparePayload preserves the original delivery for settlement and renewal.
func (app *App) preparePayload(ctx context.Context, msg *queue.Message, required bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch msg.PayloadEncoding {
	case queue.PayloadEncodingPlaintext:
		if required {
			return nil, payload.ErrEncryptionRequired
		}
		return msg.Payload, nil
	case queue.PayloadEncodingEncrypted:
		return app.payloadProtector.Open(ctx, payloadMetadata(msg), msg.Payload)
	default:
		return nil, payload.ErrUnsupportedEncoding
	}
}
