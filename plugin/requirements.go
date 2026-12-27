package plugin

// CacheRequirer optionally declares shared cache use before registration begins.
type CacheRequirer interface {
	// RequiresCache reports shared cache use without I/O or side effects.
	RequiresCache() bool
}

// QueueRequirer optionally declares shared queue use before registration begins.
type QueueRequirer interface {
	// RequiresQueue reports shared queue use without I/O or side effects.
	RequiresQueue() bool
}
