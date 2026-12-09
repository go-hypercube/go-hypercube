package event

import "context"

// Flush waits for admission watermarks captured together for all current subscriptions.
func (b *Bus) Flush(ctx context.Context) error { return b.flush(ctx, "", true) }

// Flush waits for this client's own subscriptions, including other event sources.
func (c *Client) Flush(ctx context.Context) error { return c.bus.flush(ctx, c.source, false) }

// flush captures queue watermarks under the same lock as publication.
func (b *Bus) flush(ctx context.Context, source string, all bool) error {
	ctx, cancel := context.WithTimeout(ctx, b.options.ShutdownTimeout)
	defer cancel()
	b.mu.Lock()
	targets := make(map[*Subscription]uint64)
	for s := range b.listeners {
		if all || s.source == source {
			targets[s] = s.stats.Accepted
		}
	}
	b.mu.Unlock()
	for s, target := range targets {
		if err := s.flush(ctx, target); err != nil {
			return err
		}
	}
	return nil
}

// CloseOwners atomically stops subscription admission for the supplied owners,
// then drains their workers before the caller releases those owners' resources.
// Publication from these scopes remains available until the bus itself closes.
func (b *Bus) CloseOwners(ctx context.Context, sources ...string) error {
	b.mu.Lock()
	for _, source := range sources {
		b.closedOwners[source] = true
	}
	var subscriptions []*Subscription
	for s := range b.listeners {
		if b.closedOwners[s.source] {
			s.closeLocked()
			subscriptions = append(subscriptions, s)
		}
	}
	b.mu.Unlock()
	return b.join(ctx, subscriptions)
}

// Close atomically stops all admission and drains all listener workers.
// The caller owns the bus and must stop other publishers first to retain final events.
func (b *Bus) Close(ctx context.Context) error {
	b.mu.Lock()
	b.closed = true
	subscriptions := make([]*Subscription, 0, len(b.listeners))
	for s := range b.listeners {
		s.closeLocked()
		subscriptions = append(subscriptions, s)
	}
	b.mu.Unlock()
	return b.join(ctx, subscriptions)
}

// join bounds teardown and cancels every selected worker if its budget expires.
func (b *Bus) join(ctx context.Context, subscriptions []*Subscription) error {
	ctx, cancel := context.WithTimeout(ctx, b.options.ShutdownTimeout)
	defer cancel()
	for _, s := range subscriptions {
		select {
		case <-s.done:
			continue
		default:
		}
		select {
		case <-s.done:
		case <-ctx.Done():
			for _, pending := range subscriptions {
				pending.cancel()
			}
			return ctx.Err()
		}
	}
	return nil
}
