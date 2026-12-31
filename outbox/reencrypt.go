package outbox

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/go-hypercube/go-hypercube/job/payload"
)

// ErrRotationIncomplete means some retained records could not be safely rewritten.
var ErrRotationIncomplete = errors.New("outbox key rotation incomplete")

// ReencryptOptions bounds a retained ciphertext maintenance pass.
type ReencryptOptions struct {
	// DryRun authenticates records and reports changes without writing.
	DryRun bool
	// BatchSize bounds records retained in memory; zero uses 100, maximum 1000.
	BatchSize int
	// JobProtector opens and seals nested encrypted job payloads using their separate purpose keys.
	JobProtector *payload.Protector
}

// ReencryptReport counts confirmed updates and remaining work without message contents.
type ReencryptReport struct {
	// Scanned counts examined records within the initial numeric upper boundary.
	Scanned int64
	// Updated counts confirmed committed changes.
	Updated int64
	// WouldUpdate counts proposed changes during a dry run.
	WouldUpdate int64
	// Skipped counts leased or concurrently modified records requiring another pass.
	Skipped int64
}

// rotationRecord owns one detached ciphertext snapshot for a maintenance pass.
type rotationRecord struct {
	// id advances the bounded numeric scan.
	id int64
	// publicID and state bind protection and the conditional update.
	publicID, state string
	// data is the original ciphertext used by the conditional update.
	data []byte
}

// Reencrypt rewrites retained intents and nested protected payloads to active keys.
// It never claims messages or changes delivery metadata. Cancellation may leave committed progress.
func (s *Store) Reencrypt(ctx context.Context, o ReencryptOptions) (report ReencryptReport, err error) {
	if s == nil {
		return report, ErrUnavailable
	}
	if o.BatchSize == 0 {
		o.BatchSize = 100
	}
	if o.BatchSize < 1 || o.BatchSize > 1000 {
		return report, ErrInvalidOptions
	}
	var upper int64
	if err = s.db.QueryRowContext(ctx, s.dialect.Bind(`SELECT COALESCE(MAX(id),0) FROM hypercube_outbox WHERE scope=?`), s.scope).Scan(&upper); err != nil {
		return report, safe("outbox rotation boundary failed", err)
	}
	var cursor int64
	for cursor < upper {
		rows, e := s.db.QueryContext(ctx, s.dialect.Bind(`SELECT id,message_id,state,intent FROM hypercube_outbox WHERE scope=? AND id>? AND id<=? ORDER BY id LIMIT ?`), s.scope, cursor, upper, o.BatchSize)
		if e != nil {
			return report, safe("outbox rotation scan failed", e)
		}
		batch := make([]rotationRecord, 0, o.BatchSize)
		for rows.Next() {
			var r rotationRecord
			if e = rows.Scan(&r.id, &r.publicID, &r.state, &r.data); e != nil {
				_ = rows.Close()
				return report, safe("outbox rotation scan failed", e)
			}
			batch = append(batch, r)
		}
		e = errors.Join(rows.Err(), rows.Close())
		if e != nil {
			return report, safe("outbox rotation scan failed", e)
		}
		if len(batch) == 0 {
			break
		}
		for _, r := range batch {
			cursor = r.id
			report.Scanned++
			if r.state == "leased" {
				report.Skipped++
				continue
			}
			if err = ctx.Err(); err != nil {
				return report, err
			}
			plain, e := s.protector.OpenIntent(ctx, s.scope, r.publicID, r.data)
			if e != nil {
				return report, safe("outbox rotation authentication failed", e)
			}
			var snapshot intent
			if json.Unmarshal(plain, &snapshot) != nil || snapshot.Version != 1 || snapshot.Message == nil {
				return report, ErrInvalidIntent
			}
			id, e := payload.EnvelopeKeyID(r.data)
			if e != nil {
				return report, e
			}
			changed := id != s.protector.ActiveKeyID()
			msg := snapshot.Message
			if msg.PayloadEncoding > 1 {
				return report, payload.ErrUnsupportedEncoding
			}
			if msg.PayloadEncoding == 1 {
				if !o.JobProtector.Enabled() {
					return report, payload.ErrUnavailable
				}
				m := payload.Metadata{MessageID: msg.ID, QueueName: string(snapshot.QueueName), Namespace: string(snapshot.Namespace), JobName: string(snapshot.JobName)}
				body, e := o.JobProtector.Open(ctx, m, msg.Payload)
				if e != nil {
					return report, safe("outbox nested payload authentication failed", e)
				}
				nestedID, e := payload.EnvelopeKeyID(msg.Payload)
				if e != nil {
					return report, e
				}
				if nestedID != o.JobProtector.ActiveKeyID() {
					msg.Payload, e = o.JobProtector.Seal(ctx, m, body)
					if e != nil {
						return report, safe("outbox nested payload protection failed", e)
					}
					changed = true
				}
			}
			if !changed {
				continue
			}
			if o.DryRun {
				report.WouldUpdate++
				continue
			}
			data, e := json.Marshal(snapshot)
			if e != nil {
				return report, safe("outbox rotation encoding failed", e)
			}
			sealed, e := s.protector.SealIntent(ctx, s.scope, r.publicID, data)
			if e != nil {
				return report, safe("outbox rotation protection failed", e)
			}
			result, e := s.db.ExecContext(ctx, s.dialect.Bind(`UPDATE hypercube_outbox SET intent=? WHERE scope=? AND id=? AND state=? AND intent=?`), sealed, s.scope, r.id, r.state, r.data)
			if e != nil {
				return report, safe("outbox rotation update failed", e)
			}
			n, e := result.RowsAffected()
			if e != nil {
				return report, safe("outbox rotation result failed", e)
			}
			if n == 1 {
				report.Updated++
			} else {
				report.Skipped++
			}
		}
	}
	if report.Skipped > 0 {
		return report, ErrRotationIncomplete
	}
	return report, nil
}
