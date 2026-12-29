package inspect

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/event"
)

// Options configures the collector. Redactor is required, even with previews disabled.
type Options struct {
	// Store defaults to a bounded memory history; a supplied store remains caller-owned.
	Store Store
	// Redactor removes secrets from every captured free-form string.
	Redactor Redactor
	// Previews explicitly enables selected content capture.
	Previews Previews
	// QueueSize defaults to 1,024 pending observations.
	QueueSize int
	// QueueBytes defaults to 16 MiB of pending encoded observations.
	QueueBytes int64
	// Timeout defaults to one second per redaction or storage operation.
	Timeout time.Duration
	// ShutdownTimeout caps Flush and Close waits; defaults to five seconds.
	ShutdownTimeout time.Duration
	// MaxStages defaults to 32 and is capped at 128 per invocation.
	MaxStages int
}

// Diagnostics reports loss and failures separately without exposing original data.
type Diagnostics struct {
	// Accepted counts observations admitted to the inspector.
	Accepted uint64
	// Processed counts observations processed or discarded by its worker.
	Processed uint64
	// QueueDrops counts observations rejected by count or payload admission limits.
	QueueDrops uint64
	// RedactionFailures counts redactor errors, panics and exceeded budgets.
	RedactionFailures uint64
	// StorageFailures counts storage errors, panics and exceeded budgets.
	StorageFailures uint64
	// Truncated counts observations marked as incomplete previews or truncated data.
	Truncated uint64
	// Retention reports storage count, payload bytes, and evictions.
	Retention Retention
	// Bus includes lifetime application listener counters and current listener snapshots.
	Bus event.Diagnostics
}

// queued owns one immutable observation and its admission byte charge.
type queued struct {
	// observation contains detached capture data.
	observation Observation
	// bytes is released when processing starts.
	bytes int64
}

// adapter turns one typed event into explicitly selected diagnostic fields.
type adapter func(context.Context, event.Envelope) Observation

// Inspector owns one processing worker and, after Attach, a host subscription.
// Close after application shutdown to retain terminal lifecycle notifications.
type Inspector struct {
	// options is immutable normalized configuration.
	options Options
	// store retains redacted observations.
	store Store
	// mu protects admission, counters, attachment and adapters.
	mu sync.Mutex
	// pending is closed under mu after admission stops.
	pending chan queued
	// queuedBytes counts pending payload charges.
	queuedBytes int64
	// closed rejects admission and attachment.
	closed bool
	// subscription is owned by the application bus and joined during Close.
	subscription *event.Subscription
	// client supplies host-wide listener diagnostics.
	client *event.Client
	// adapters holds exact-type custom registrations.
	adapters map[reflect.Type]adapter
	// stats holds safe aggregate counters.
	stats Diagnostics
	// changed wakes processing watermark waiters.
	changed chan struct{}
	// ctx cancels cooperative worker operations on unsuccessful shutdown.
	ctx context.Context
	// cancel interrupts cooperative storage or redaction callbacks.
	cancel context.CancelFunc
	// done closes when the processing worker exits.
	done chan struct{}
}

// New validates configuration and starts the inspector's single processing worker.
func New(options Options) (*Inspector, error) {
	if options.Redactor == nil || options.QueueSize < 0 || options.QueueBytes < 0 || options.Timeout < 0 || options.ShutdownTimeout < 0 || options.MaxStages < 0 {
		return nil, ErrInvalidOptions
	}
	if options.QueueSize == 0 {
		options.QueueSize = 1024
	}
	if options.QueueBytes == 0 {
		options.QueueBytes = 16 << 20
	}
	if options.Timeout == 0 {
		options.Timeout = time.Second
	}
	if options.ShutdownTimeout == 0 {
		options.ShutdownTimeout = 5 * time.Second
	}
	if options.MaxStages == 0 {
		options.MaxStages = 32
	}
	options.MaxStages = min(options.MaxStages, 128)
	if options.Store == nil {
		options.Store, _ = NewMemoryStore(StoreOptions{})
	}
	ctx, cancel := context.WithCancel(event.Suppress(context.Background()))
	i := &Inspector{options: options, store: options.Store, pending: make(chan queued, options.QueueSize), adapters: make(map[reflect.Type]adapter), ctx: ctx, cancel: cancel, done: make(chan struct{}), changed: make(chan struct{})}
	go i.run()
	return i, nil
}

// Store returns the caller-readable history; direct writes must already be redacted.
func (i *Inspector) Store() Store { return i.store }

// Attach installs collection before app.Setup; application execution never waits on storage.
func (i *Inspector) Attach(a *app.App) error {
	if a == nil {
		return ErrInvalidOptions
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed || i.subscription != nil {
		return ErrAttached
	}
	sub, err := a.Events().Observe(event.ListenerOptions{Name: "inspect", BufferSize: i.options.QueueSize}, func(ctx context.Context, e event.Envelope) error {
		if e.Suppressed || event.Suppressed(ctx) {
			return nil
		}
		i.mu.Lock()
		adapt := i.adapters[reflect.TypeOf(e.Data)]
		i.mu.Unlock()
		var o Observation
		if adapt != nil {
			o = adapt(ctx, e)
		} else {
			o = builtin(e)
		}
		if o.Source == "" {
			o.Source = e.Source
		}
		if o.Time.IsZero() {
			o.Time = e.Time
		}
		i.Record(ctx, o)
		return nil
	})
	if err != nil {
		return err
	}
	i.subscription = sub
	i.client = a.Events()
	return nil
}

// Register installs a typed adapter for a companion or custom concrete event.
// The callback runs on the bus worker, must honor cancellation, and must return
// only explicitly selected fields; panics are accounted by the event bus.
func Register[T any](i *Inspector, convert func(context.Context, T) Observation) error {
	if i == nil || convert == nil || reflect.TypeFor[T]().Kind() == reflect.Interface {
		return ErrInvalidOptions
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		return ErrAttached
	}
	i.adapters[reflect.TypeFor[T]()] = func(ctx context.Context, e event.Envelope) Observation { return convert(ctx, e.Data.(T)) }
	return nil
}

// Record snapshots explicit diagnostics using bounded nonblocking admission.
// It never retains ctx, request objects, or application-owned mutable containers.
func (i *Inspector) Record(ctx context.Context, o Observation) bool {
	if event.Suppressed(ctx) {
		return false
	}
	if o.ID == "" {
		o.ID = rand.Text()
	}
	if o.Category == "" {
		o.Category = "custom"
	}
	if o.Time.IsZero() {
		o.Time = time.Now().UTC()
	}
	a := event.ActivityFrom(ctx)
	if o.ActivityID == "" {
		o.ActivityID = a.ID
	}
	if o.ParentID == "" {
		o.ParentID = a.ParentID
	}
	if o.RootID == "" {
		o.RootID = a.RootID
	}
	o.MaxStages = i.options.MaxStages
	// Refuse unbounded input before allocating an encoded copy or invoking redaction.
	size := metadataSize(o)
	data := make(map[string]string, min(len(o.Data), 128))
	for k, v := range o.Data {
		if (o.Category == "mail" || o.Category == "sms") && !i.options.Previews.Content && (k == "subject" || k == "text" || k == "html" || k == "body") {
			continue
		}
		size += len(k) + len(v)
		if size > 64<<10 || len(data) >= 128 {
			break
		}
		data[k] = v
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		return false
	}
	if size > 64<<10 || len(o.Data) > 128 {
		i.stats.QueueDrops++
		return false
	}
	o.Data = data
	b, _ := json.Marshal(o)
	charge := int64(len(b))
	if charge > 64<<10 || i.queuedBytes+charge > i.options.QueueBytes {
		i.stats.QueueDrops++
		return false
	}
	o = detachObservation(o)
	select {
	case i.pending <- queued{observation: o, bytes: charge}:
		i.queuedBytes += charge
		i.stats.Accepted++
		return true
	default:
		i.stats.QueueDrops++
		return false
	}
}

// run serializes normalization, redaction and storage without blocking application work.
func (i *Inspector) run() {
	defer close(i.done)
	defer i.cancel()
	for q := range i.pending {
		i.mu.Lock()
		i.queuedBytes -= q.bytes
		i.mu.Unlock()
		if i.ctx.Err() == nil {
			o, ok := i.redact(q.observation)
			if ok {
				if o.Truncated {
					i.mu.Lock()
					i.stats.Truncated++
					i.mu.Unlock()
				}
				if !i.apply(o) {
					i.mu.Lock()
					i.stats.StorageFailures++
					i.mu.Unlock()
				}
				if o.Category != "errors" && (o.Error != "" || o.Data["stack"] != "") {
					errorEntry := o
					errorEntry.ID = o.ID + ":error"
					errorEntry.Category = "errors"
					errorEntry.Status = "failed"
					errorEntry.Instant = true
					errorEntry.Data = map[string]string{"origin": o.ID, "stack": o.Data["stack"]}
					if !i.apply(errorEntry) {
						i.mu.Lock()
						i.stats.StorageFailures++
						i.mu.Unlock()
					}
				}
			} else {
				i.mu.Lock()
				i.stats.RedactionFailures++
				i.mu.Unlock()
			}
		}
		i.mu.Lock()
		i.stats.Processed++
		close(i.changed)
		i.changed = make(chan struct{})
		i.mu.Unlock()
	}
}

// redact discards the whole observation on panic, failure, timeout or expansion overflow.
func (i *Inspector) redact(o Observation) (out Observation, ok bool) {
	ctx, cancel := context.WithTimeout(i.ctx, i.options.Timeout)
	defer cancel()
	defer func() {
		if recover() != nil {
			out = Observation{}
			ok = false
		}
	}()
	fields := map[string]*string{"id": &o.ID, "category": &o.Category, "source": &o.Source, "title": &o.Title, "status": &o.Status, "phase": &o.Phase, "error": &o.Error, "activity_id": &o.ActivityID, "parent_id": &o.ParentID, "root_id": &o.RootID, "message_id": &o.MessageID}
	outputBytes := 0
	for key, value := range fields {
		v, err := i.options.Redactor(ctx, key, *value)
		if err != nil || ctx.Err() != nil {
			return Observation{}, false
		}
		outputBytes += len(v)
		if outputBytes > 64<<10 {
			return Observation{}, false
		}
		*value = strings.Clone(v)
	}
	data := make(map[string]string, len(o.Data))
	for key, value := range o.Data {
		if secret(key) {
			continue
		}
		k, err := i.options.Redactor(ctx, "field", key)
		if err != nil || ctx.Err() != nil || len(k) > 64<<10 {
			return Observation{}, false
		}
		v, err := i.options.Redactor(ctx, key, value)
		if err != nil || ctx.Err() != nil {
			return Observation{}, false
		}
		outputBytes += len(k) + len(v)
		if outputBytes > 64<<10 {
			return Observation{}, false
		}
		data[strings.Clone(k)] = strings.Clone(v)
	}
	o.Data = data
	b, _ := json.Marshal(o)
	if len(b) > 64<<10 || o.ID == "" || o.Category == "" {
		return Observation{}, false
	}
	return o, true
}

// apply isolates storage panics and uses an independently bounded context.
func (i *Inspector) apply(o Observation) (ok bool) {
	ctx, cancel := context.WithTimeout(i.ctx, i.options.Timeout)
	defer cancel()
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	err := i.store.Apply(ctx, o)
	return err == nil && ctx.Err() == nil
}

// Flush waits for current bus admissions followed by the inspector's processing watermark.
func (i *Inspector) Flush(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, i.options.ShutdownTimeout)
	defer cancel()
	i.mu.Lock()
	sub := i.subscription
	i.mu.Unlock()
	if sub != nil {
		if err := sub.Flush(ctx); err != nil {
			return err
		}
	}
	i.mu.Lock()
	target := i.stats.Accepted
	i.mu.Unlock()
	for {
		i.mu.Lock()
		done := i.stats.Processed >= target
		changed := i.changed
		i.mu.Unlock()
		if done {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Close stops collection and drains accepted observations. A timed-out Close cancels
// cooperative callbacks; call Close again to join collaborators that returned later.
func (i *Inspector) Close(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, i.options.ShutdownTimeout)
	defer cancel()
	i.mu.Lock()
	sub := i.subscription
	i.mu.Unlock()
	var subErr error
	if sub != nil {
		subErr = sub.Close(ctx)
	}
	i.mu.Lock()
	if !i.closed {
		i.closed = true
		close(i.pending)
	}
	i.mu.Unlock()
	if subErr != nil {
		i.cancel()
		return subErr
	}
	select {
	case <-i.done:
		return nil
	case <-ctx.Done():
		i.cancel()
		return ctx.Err()
	}
}

// Diagnostics returns safe counters; a storage failure never discloses its raw error.
func (i *Inspector) Diagnostics(ctx context.Context) (d Diagnostics) {
	i.mu.Lock()
	d = i.stats
	client := i.client
	i.mu.Unlock()
	if client != nil {
		d.Bus = client.Diagnostics()
	}
	ctx, cancel := context.WithTimeout(event.Suppress(ctx), i.options.Timeout)
	defer cancel()
	defer func() {
		if recover() != nil {
			d.StorageFailures++
		}
	}()
	stats, err := i.store.Stats(ctx)
	if err != nil || ctx.Err() != nil {
		d.StorageFailures++
	} else {
		d.Retention = stats
	}
	return d
}

// secret rejects credential and known secret field names regardless of preview settings.
func secret(key string) bool {
	key = strings.ToLower(strings.NewReplacer("-", "", "_", "", ".", "").Replace(key))
	for _, part := range []string{"authorization", "cookie", "password", "passwd", "secret", "token", "apikey", "credential", "privatekey"} {
		if strings.Contains(key, part) {
			return true
		}
	}
	return false
}
