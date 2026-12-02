// Package requeststate shares request metadata and completion work between web
// and its middleware without exposing mutable state as public API.
package requeststate

import (
	"context"
	"log/slog"
	"mime/multipart"
	"net"
	"net/netip"
	"sync"
)

// contextKey identifies Hypercube's request metadata in derived contexts.
type contextKey struct{}

// State retains correlation metadata and cleanup until all request participants finish.
type State struct {
	// mu protects metadata and completion registrations across native callbacks.
	mu sync.Mutex
	// id correlates this request with logs and response headers.
	id string
	// ip is the full client address, initially derived from the socket peer.
	ip netip.Addr
	// done prevents completion work from running more than once.
	done bool
	// cleanup runs in reverse registration order at request completion.
	cleanup []func()
	// forms deduplicates multipart cleanup across cloned request objects.
	forms map[*multipart.Form]struct{}
}

// Ensure returns existing request state or attaches state initialized from peer.
// The owner must call Complete on newly created state when the request lifetime ends.
func Ensure(ctx context.Context, peer string) (context.Context, *State, bool) {
	if state := FromContext(ctx); state != nil {
		return ctx, state, false
	}
	state := &State{ip: PeerIP(peer)}
	return context.WithValue(ctx, contextKey{}, state), state, true
}

// FromContext returns shared metadata, or nil outside a prepared web request.
func FromContext(ctx context.Context) *State {
	state, _ := ctx.Value(contextKey{}).(*State)
	return state
}

// PeerIP parses a socket address or bare IP, preserving IPv6 and unmapping IPv4.
func PeerIP(peer string) netip.Addr {
	if host, _, err := net.SplitHostPort(peer); err == nil {
		peer = host
	}
	ip, _ := netip.ParseAddr(peer)
	return ip.Unmap()
}

// SetID records the request correlation identifier.
func (s *State) SetID(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.id = id
}

// ID returns the current correlation identifier.
func (s *State) ID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.id
}

// SetIP records an address resolved using the configured proxy trust policy.
func (s *State) SetIP(ip netip.Addr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ip = ip
}

// IP returns the current client address.
func (s *State) IP() netip.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ip
}

// Logger adds a consistent snapshot of request metadata to base.
func (s *State) Logger(base *slog.Logger) *slog.Logger {
	s.mu.Lock()
	id, ip := s.id, s.ip
	s.mu.Unlock()
	if id != "" {
		base = base.With("request_id", id)
	}
	if ip.IsValid() {
		base = base.With("client_ip", ip.String())
	}
	return base
}

// OnDone registers request completion work, running it immediately if already done.
func (s *State) OnDone(fn func()) {
	s.mu.Lock()
	if !s.done {
		s.cleanup = append(s.cleanup, fn)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	fn()
}

// TrackForm schedules removal once per multipart form, including across request clones.
func (s *State) TrackForm(form *multipart.Form, report func(error)) {
	if form == nil {
		return
	}
	s.mu.Lock()
	if _, tracked := s.forms[form]; tracked {
		s.mu.Unlock()
		return
	}
	if s.forms == nil {
		s.forms = make(map[*multipart.Form]struct{})
	}
	s.forms[form] = struct{}{}
	s.mu.Unlock()
	s.OnDone(func() {
		if err := form.RemoveAll(); err != nil {
			report(err)
		}
	})
}

// Complete runs cleanup once, outside the lock, after the last request participant exits.
func (s *State) Complete() {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	cleanup := s.cleanup
	s.cleanup = nil
	s.mu.Unlock()
	for i := len(cleanup) - 1; i >= 0; i-- {
		cleanup[i]()
	}
}
