// Package event provides scoped, asynchronous, best-effort notifications.
// Publishers and listeners must treat payloads, including referenced data, as immutable.
package event

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"sync"
	"time"
)

// Publication and registration errors never represent listener delivery failures.
var (
	ErrClosed            = errors.New("event bus or listener owner is closed")
	ErrNilEvent          = errors.New("event payload must not be nil")
	ErrInvalidListener   = errors.New("invalid event listener")
	ErrDuplicateListener = errors.New("event listener name is already registered")
	ErrInvalidOptions    = errors.New("invalid event options")
)

// Options configures defaults for an independently owned bus.
type Options struct {
	// BufferSize defaults to 256 pending events per listener.
	BufferSize int
	// Timeout defaults to five seconds per callback; cancellation is cooperative.
	Timeout time.Duration
	// ShutdownTimeout caps flush and close waits and defaults to thirty seconds.
	ShutdownTimeout time.Duration
	// Logger receives listener diagnostics outside the publication path.
	Logger *slog.Logger
}

// ListenerOptions identifies a subscription and optionally overrides bus defaults.
type ListenerOptions struct {
	// Name must be nonempty and unique within the subscribing client's source.
	Name string
	// BufferSize overrides the pending-event capacity; zero uses the bus default.
	BufferSize int
	// Timeout overrides the callback timeout; zero uses the bus default.
	Timeout time.Duration
}

// Envelope identifies an immutable payload and its publishing scope.
type Envelope struct {
	// Source is the host or plugin namespace assigned by the publisher's client.
	Source string
	// Time is when the publication was admitted, in UTC.
	Time time.Time
	// Activity carries detached execution correlation.
	Activity Activity
	// Suppressed prevents inspectors from collecting their own work.
	Suppressed bool
	// Data is the original concrete payload, without serialization or copying.
	Data any
}

// Bus owns subscriptions and their workers. Its owner must call Close.
type Bus struct {
	// mu serializes admission, registration, closure and delivery accounting.
	mu sync.Mutex
	// options holds normalized immutable defaults.
	options Options
	// listeners retains subscriptions until their workers exit.
	listeners map[*Subscription]struct{}
	// closedOwners prevents new subscriptions during resource cleanup.
	closedOwners map[string]bool
	// total retains aggregate counters without retaining closed subscriptions.
	total Statistics
	// closed rejects all publication and subscription after global shutdown begins.
	closed bool
}

// Client publishes with a fixed source and owns subscriptions under that source.
// It cannot close the bus or another owner's subscriptions.
type Client struct {
	// bus is the application-owned notification bus.
	bus *Bus
	// source identifies both publication source and subscription ownership.
	source string
}

// New validates defaults and creates a bus without starting workers.
func New(options Options) (*Bus, error) {
	if options.BufferSize < 0 || options.Timeout < 0 || options.ShutdownTimeout < 0 {
		return nil, ErrInvalidOptions
	}
	if options.BufferSize == 0 {
		options.BufferSize = 256
	}
	if options.Timeout == 0 {
		options.Timeout = 5 * time.Second
	}
	if options.ShutdownTimeout == 0 {
		options.ShutdownTimeout = 30 * time.Second
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	return &Bus{options: options, listeners: make(map[*Subscription]struct{}), closedOwners: make(map[string]bool)}, nil
}

// Client returns a lightweight scope. A nonempty source is required when used.
func (b *Bus) Client(source string) *Client { return &Client{bus: b, source: source} }

// Publish independently admits or drops a notification for each matching listener.
// Publisher cancellation does not suppress outcomes of work already committed.
// Errors concern invalid payloads or closed publication, never listener outcomes.
func (c *Client) Publish(ctx context.Context, payload any) error {
	if c == nil || c.bus == nil {
		return ErrClosed
	}
	if c.source == "" {
		return ErrInvalidOptions
	}
	if nilPayload(payload) {
		return ErrNilEvent
	}
	b := c.bus
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrClosed
	}
	b.publishLocked(ctx, c.source, payload)
	return nil
}

// publishLocked admits a validated payload, including the owner's final snapshot.
// The caller must hold b.mu and decide whether publication is still allowed.
func (b *Bus) publishLocked(ctx context.Context, source string, payload any) {
	var delivery notification
	prepared := false
	for s := range b.listeners {
		if s.closing || (s.kind != nil && s.kind != reflect.TypeOf(payload)) {
			continue
		}
		if !prepared {
			delivery = notification{ctx: context.WithoutCancel(ctx), envelope: Envelope{Source: source, Time: time.Now().UTC(), Activity: ActivityFrom(ctx), Suppressed: Suppressed(ctx), Data: payload}}
			prepared = true
		}
		select {
		case s.pending <- delivery:
			s.stats.Accepted++
			b.total.Accepted++
		default:
			s.stats.Dropped++
			b.total.Dropped++
		}
	}
}

// nilPayload recognizes both untyped nil and typed nil reference values.
func nilPayload(payload any) bool {
	if payload == nil {
		return true
	}
	v := reflect.ValueOf(payload)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

// Subscribe registers a handler for T's exact concrete type, without interface matching.
func Subscribe[T any](client *Client, options ListenerOptions, handler func(context.Context, T) error) (*Subscription, error) {
	kind := reflect.TypeFor[T]()
	if kind.Kind() == reflect.Interface || handler == nil {
		return nil, ErrInvalidListener
	}
	return client.subscribe(kind, options, func(ctx context.Context, e Envelope) error { return handler(ctx, e.Data.(T)) })
}

// Observe registers a handler for every concrete event type on the bus.
func (c *Client) Observe(options ListenerOptions, handler func(context.Context, Envelope) error) (*Subscription, error) {
	return c.subscribe(nil, options, handler)
}

// subscribe installs one queue and starts its single owned delivery worker.
func (c *Client) subscribe(kind reflect.Type, options ListenerOptions, handler func(context.Context, Envelope) error) (*Subscription, error) {
	if c == nil || c.bus == nil {
		return nil, ErrClosed
	}
	if c.source == "" || options.Name == "" || options.BufferSize < 0 || options.Timeout < 0 || handler == nil {
		return nil, ErrInvalidListener
	}
	b := c.bus
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.closedOwners[c.source] {
		return nil, ErrClosed
	}
	for s := range b.listeners {
		if s.source == c.source && s.name == options.Name {
			return nil, ErrDuplicateListener
		}
	}
	if options.BufferSize == 0 {
		options.BufferSize = b.options.BufferSize
	}
	if options.Timeout == 0 {
		options.Timeout = b.options.Timeout
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Subscription{bus: b, source: c.source, name: options.Name, kind: kind, timeout: options.Timeout, handler: handler, pending: make(chan notification, options.BufferSize), ctx: ctx, cancel: cancel, done: make(chan struct{}), changed: make(chan struct{})}
	b.listeners[s] = struct{}{}
	go s.run()
	return s, nil
}
