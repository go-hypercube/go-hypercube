package app

import "github.com/go-hypercube/go-hypercube/event"

// LifecycleEvent observes an actual setup, boot or shutdown transition.
type LifecycleEvent struct {
	// Operation identifies the lifecycle action and its outcome.
	event.Operation
}

// Events returns the host-owned event client. Install startup observers before Setup.
// Flush waits only for host-owned subscriptions, not plugin subscriptions.
func (app *App) Events() *event.Client { return app.eventClient(hostAppNamespace) }

// eventClient attributes malformed or unowned actions to the host observer scope,
// while their typed payloads retain the original namespace for diagnosis.
func (app *App) eventClient(namespace string) *event.Client {
	if namespace == "" {
		namespace = hostAppNamespace
	}
	return app.events.Client(namespace)
}
