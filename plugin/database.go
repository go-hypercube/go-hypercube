package plugin

// DatabaseRequirer optionally declares a plugin's need for the shared SQL connection.
// Setup checks all declarations before entering any plugin registration callbacks.
// Implement it when registration, boot, or plugin-owned work needs shared SQL.
type DatabaseRequirer interface {
	// RequiresDatabase reports shared SQL use without I/O or side effects.
	RequiresDatabase() bool
}
