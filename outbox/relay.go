package outbox

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/jobcontext"
	"github.com/go-hypercube/go-hypercube/internal/reflectutil"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/observe"
	"github.com/go-hypercube/go-hypercube/queue"
)

// RelayOptions bounds relay concurrency, waiting, and recoverable delivery attempts.
type RelayOptions struct {
	// Observer receives detached confirmed transitions and must return promptly. Panics are isolated.
	Observer func(context.Context, Notification)
	// Concurrency defaults to one consumer, each owning at most one record.
	Concurrency int
	// PollInterval defaults to one second between empty claims or claim failures.
	PollInterval time.Duration
	// PublishTimeout defaults to ten seconds.
	PublishTimeout time.Duration
	// StorageTimeout defaults to five seconds, including detached settlement.
	StorageTimeout time.Duration
	// LeaseDuration defaults to thirty seconds and must exceed publish plus two storage budgets.
	LeaseDuration time.Duration
	// RetryInitial defaults to one second.
	RetryInitial time.Duration
	// RetryMax defaults to five minutes; transient failures have no attempt limit.
	RetryMax time.Duration
	// ErrorHandler receives safe diagnostics concurrently; nil uses structured logging.
	ErrorHandler func(error)
}

// defaults validates options and fills explicitly documented zero values.
func (o *RelayOptions) defaults() error {
	if o.Concurrency == 0 {
		o.Concurrency = 1
	}
	if o.PollInterval == 0 {
		o.PollInterval = time.Second
	}
	if o.PublishTimeout == 0 {
		o.PublishTimeout = 10 * time.Second
	}
	if o.StorageTimeout == 0 {
		o.StorageTimeout = 5 * time.Second
	}
	if o.LeaseDuration == 0 {
		o.LeaseDuration = 30 * time.Second
	}
	if o.RetryInitial == 0 {
		o.RetryInitial = time.Second
	}
	if o.RetryMax == 0 {
		o.RetryMax = 5 * time.Minute
	}
	if o.Concurrency < 1 || o.PollInterval < 0 || o.PublishTimeout < 0 || o.StorageTimeout < 0 || o.LeaseDuration <= o.PublishTimeout || (o.LeaseDuration-o.PublishTimeout)/2 <= o.StorageTimeout || o.RetryInitial < 0 || o.RetryMax < o.RetryInitial {
		return ErrInvalidOptions
	}
	if o.ErrorHandler == nil {
		o.ErrorHandler = func(err error) { slog.Error("outbox relay failure", "err", err) }
	}
	original := o.ErrorHandler
	o.ErrorHandler = func(err error) { defer func() { _ = recover() }(); original(err) }
	return nil
}

// claim holds a database-fenced delivery lease and encrypted snapshot.
type claim struct {
	// id is the numeric storage identity.
	id int64
	// publicID is the stable queue identity.
	publicID string
	// token grants settlement authority only until lease expiry.
	token string
	// data remains ciphertext until the relay opens it.
	data []byte
	// attempts controls capped retry backoff.
	attempts int64
}

// Relay blocks until ctx ends and all consumers finish bounded settlement.
// Cancel and wait before closing the database, queue, or application.
func (s *Store) Relay(ctx context.Context, target queue.Queue, options RelayOptions) error {
	if reflectutil.IsNil(target) {
		return ErrInvalidOptions
	}
	if err := options.defaults(); err != nil {
		return err
	}
	var wg sync.WaitGroup
	for range options.Concurrency {
		wg.Go(func() {
			for ctx.Err() == nil {
				c, err := s.claim(ctx, options)
				if err != nil && !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
					notify(ctx, options.Observer, Notification{Operation: event.Operation{ID: rand.Text(), Action: "relay", Status: event.Failed}, Scope: s.scope, Phase: "claim_failed", Reason: "claim_failed"})
					options.ErrorHandler(err)
				}
				if err != nil {
					if !wait(ctx, options.PollInterval) {
						return
					}
					continue
				}
				s.deliver(ctx, target, c, options)
			}
		})
	}
	wg.Wait()
	return nil
}

// claim atomically reserves one eligible committed record without queue I/O.
func (s *Store) claim(parent context.Context, o RelayOptions) (claim, error) {
	ctx, cancel := context.WithTimeout(parent, o.StorageTimeout)
	defer cancel()
	c := claim{token: rand.Text()}
	now := s.dialect.NowMicros()
	eligible := `scope=? AND ((state='pending' AND next_at<=` + now + `) OR (state='leased' AND lease_until<=` + now + `))`
	txopts := &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	if s.dialect == database.SQLite {
		txopts = nil
	}
	tx, err := s.db.BeginTx(ctx, txopts)
	if err != nil {
		return c, safe("outbox claim begin failed", err)
	}
	defer func() { _ = tx.Rollback() }()
	if s.dialect == database.SQLite {
		q := `UPDATE hypercube_outbox SET state='leased',lease_token=?,lease_until=` + now + `+?,attempts=attempts+1 WHERE id=(SELECT id FROM hypercube_outbox WHERE ` + eligible + ` ORDER BY id LIMIT 1) RETURNING id,message_id,intent,attempts`
		err = tx.QueryRowContext(ctx, s.dialect.Bind(q), c.token, o.LeaseDuration.Microseconds(), s.scope).Scan(&c.id, &c.publicID, &c.data, &c.attempts)
	} else {
		q := `SELECT id,message_id,intent,attempts FROM hypercube_outbox WHERE ` + eligible + ` ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED`
		err = tx.QueryRowContext(ctx, s.dialect.Bind(q), s.scope).Scan(&c.id, &c.publicID, &c.data, &c.attempts)
		if err == nil {
			_, err = tx.ExecContext(ctx, s.dialect.Bind(`UPDATE hypercube_outbox SET state='leased',lease_token=?,lease_until=`+now+`+?,attempts=attempts+1 WHERE id=?`), c.token, o.LeaseDuration.Microseconds(), c.id)
			c.attempts++
		}
	}
	if err != nil {
		return c, safe("outbox claim failed", err)
	}
	err = tx.Commit()
	return c, safe("outbox claim commit failed", err)
}

// deliver attempts one handoff; every path retains recoverable intent until acceptance.
func (s *Store) deliver(ctx context.Context, target queue.Queue, c claim, o RelayOptions) {
	state, reason := "pending", "enqueue_uncertain"
	started := time.Now()
	n := Notification{Operation: event.Operation{ID: rand.Text(), Action: "relay", Status: event.Started}, Phase: "claimed", Scope: s.scope, MessageID: c.publicID, Attempt: c.attempts}
	parent := event.ActivityFrom(ctx)
	root := parent.RootID
	if root == "" {
		root = n.ID
	}
	ctx = event.WithActivity(ctx, event.Activity{ID: n.ID, ParentID: parent.ID, RootID: root})
	notify(ctx, o.Observer, n)
	ctx, production := observe.Start(ctx, observe.FromContext(ctx), observe.Operation{Component: "outbox", Name: "deliver", Kind: observe.KindInternal})
	emit := func(phase string, status event.Status) {
		n.Phase = phase
		n.Status = status
		n.Duration = time.Since(started)
		n.Reason = reason
		notify(ctx, o.Observer, n)
		if production != nil {
			outcome := observe.OutcomeSuccess
			if status == event.Failed {
				outcome = observe.OutcomeError
			}
			production.Event(observe.Stage{Name: phase, Outcome: outcome, ErrorClass: reason, Duration: n.Duration})
		}
	}

	defer func() {
		if recover() != nil {
			state, reason = "pending", "relay_panic"
		}
		settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), o.StorageTimeout)
		defer cancel()
		if err := s.settle(settle, c, state, reason, backoff(c.attempts, o)); err != nil {
			o.ErrorHandler(err)
			reason = "settlement_failed"
			phase := "settlement_failed"
			if errors.Is(err, ErrLeaseLost) {
				reason = "lease_lost"
				phase = reason
			}
			emit(phase, event.Failed)
		} else {
			n.RetryDelay = 0
			phase := state
			status := event.Completed
			if state == "pending" {
				phase = "retry_scheduled"
				status = event.Failed
				n.RetryDelay = backoff(c.attempts, o)
			}
			if state == "blocked" {
				status = event.Failed
			}
			emit(phase, status)
		}
		if production != nil {
			outcome := observe.OutcomeSuccess
			if n.Status == event.Failed {
				outcome = observe.OutcomeError
			}
			production.End(observe.Result{Outcome: outcome, ErrorClass: reason})
		}
	}()
	if ctx.Err() != nil {
		reason = "canceled"
		return
	}
	data, err := s.protector.OpenIntent(ctx, s.scope, c.publicID, c.data)
	if err != nil {
		if ctx.Err() != nil {
			reason = "canceled"
			return
		}
		state, reason = "blocked", "invalid_intent"
		if errors.Is(err, payload.ErrUnknownKey) {
			reason = "unknown_key"
		}
		o.ErrorHandler(safe("outbox intent rejected", err))
		return
	}
	var snapshot intent
	err = json.Unmarshal(data, &snapshot)
	if snapshot.Message != nil {
		snapshot.Message.QueueName = string(snapshot.QueueName)
		snapshot.Message.Namespace = string(snapshot.Namespace)
		snapshot.Message.JobName = string(snapshot.JobName)
	}
	if err != nil || snapshot.Version != 1 || snapshot.Message == nil || snapshot.Message.ID != c.publicID || snapshot.Message.QueueName == "" || snapshot.Message.JobName == "" || snapshot.Message.Delay < 0 || snapshot.Message.VisibilityTimeout < 0 || snapshot.Message.DriverData != nil || snapshot.Message.Attempt != 0 {
		state, reason = "blocked", "invalid_intent"
		o.ErrorHandler(ErrInvalidIntent)
		return
	}
	n.Namespace = snapshot.Message.Namespace
	n.JobName = snapshot.Message.JobName
	n.QueueName = snapshot.Message.QueueName
	instrumentation := observe.FromContext(ctx)
	ctx = jobcontext.Extract(ctx, instrumentation, snapshot.Message.Extra)
	var publishing observe.Scope
	ctx, publishing = observe.Start(ctx, instrumentation, observe.Operation{Component: "outbox", Name: "publish", Kind: observe.KindProducer, Namespace: n.Namespace, Queue: n.QueueName})
	publishDone := false
	defer func() {
		if !publishDone {
			publishing.End(observe.Result{Outcome: observe.OutcomeError, ErrorClass: "panic"})
		}
	}()
	publish, cancel := context.WithTimeout(ctx, o.PublishTimeout)
	defer cancel()
	err = target.Push(publish, snapshot.Message)
	outcome := observe.OutcomeSuccess
	if err != nil && !duplicate(err, snapshot.Message) {
		outcome = observe.OutcomeError
	}
	errorClass := ""
	if outcome == observe.OutcomeError {
		errorClass = observe.Classify(err)
	}
	publishing.End(observe.Result{Outcome: outcome, ErrorClass: errorClass})
	publishDone = true
	if err == nil || duplicate(err, snapshot.Message) {
		state, reason = "sent", ""
		emit("accepted", event.Started)
		return
	}
	var batch *queue.BatchError
	if errors.As(err, &batch) && len(batch.Failed) == 1 && batch.Failed[0].Msg == snapshot.Message && errors.Is(batch.Failed[0].Err, queue.ErrInvalidArgument) {
		state, reason = "blocked", "enqueue_rejected"
	}
	o.ErrorHandler(safe("outbox enqueue failed", err))
}

// duplicate recognizes only the single attempted message's retained-ID rejection.
func duplicate(err error, msg *queue.Message) bool {
	var batch *queue.BatchError
	return errors.As(err, &batch) && len(batch.Failed) == 1 && batch.Failed[0].Index == 0 && batch.Failed[0].Msg == msg && errors.Is(batch.Failed[0].Err, queue.ErrAlreadyExists)
}

// settle changes state only while this claim still has authority.
func (s *Store) settle(ctx context.Context, c claim, state, reason string, delay time.Duration) error {
	now := s.dialect.NowMicros()
	sent := "0"
	if state == "sent" {
		sent = now
	}
	q := `UPDATE hypercube_outbox SET state=?,reason=?,next_at=` + now + `+?,sent_at=` + sent + `,lease_token='',lease_until=0 WHERE scope=? AND id=? AND state='leased' AND lease_token=? AND lease_until>` + now
	r, err := s.db.ExecContext(ctx, s.dialect.Bind(q), state, reason, delay.Microseconds(), s.scope, c.id, c.token)
	if err != nil {
		return safe("outbox settlement failed", err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return safe("outbox settlement result failed", err)
	}
	if n != 1 {
		return ErrLeaseLost
	}
	return nil
}

// backoff doubles without overflowing and caps at RetryMax.
func backoff(attempt int64, o RelayOptions) time.Duration {
	d := o.RetryInitial
	for attempt > 1 && d < o.RetryMax {
		if d > o.RetryMax/2 {
			return o.RetryMax
		}
		d *= 2
		attempt--
	}
	return min(d, o.RetryMax)
}

// wait owns and cancels its timer when the relay stops.
func wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
