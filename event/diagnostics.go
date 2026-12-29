package event

import "sort"

// ListenerSnapshot reports a currently owned subscription without retaining it.
type ListenerSnapshot struct {
	// Owner identifies the subscribing namespace.
	Owner string
	// Name identifies the listener within its owner.
	Name string
	// Closing indicates that ingress has stopped and the worker is draining.
	Closing bool
	// Statistics reports this listener's counters.
	Statistics Statistics
}

// Diagnostics retains lifetime totals and snapshots only currently owned workers.
type Diagnostics struct {
	// Total includes counters for listeners that have already closed.
	Total Statistics
	// Listeners contains detached snapshots ordered by owner and name.
	Listeners []ListenerSnapshot
}

// Diagnostics returns host-level counters across every namespace.
func (c *Client) Diagnostics() Diagnostics {
	if c == nil || c.bus == nil {
		return Diagnostics{}
	}
	return c.bus.Diagnostics()
}

// Diagnostics returns a consistent lifetime aggregate and current listener list.
func (b *Bus) Diagnostics() Diagnostics {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := Diagnostics{Total: b.total, Listeners: make([]ListenerSnapshot, 0, len(b.listeners))}
	for s := range b.listeners {
		d.Listeners = append(d.Listeners, ListenerSnapshot{Owner: s.source, Name: s.name, Closing: s.closing, Statistics: s.stats})
	}
	sort.Slice(d.Listeners, func(i, j int) bool {
		if d.Listeners[i].Owner == d.Listeners[j].Owner {
			return d.Listeners[i].Name < d.Listeners[j].Name
		}
		return d.Listeners[i].Owner < d.Listeners[j].Owner
	})
	return d
}
