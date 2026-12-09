package auth

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/go-hypercube/go-hypercube/i18n"

	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/go-hypercube/go-hypercube/session"
	"github.com/go-hypercube/go-hypercube/web"
)

// Plugin registers auth services, routes, migrations, and owned delivery workers.
type Plugin struct {
	// options holds the copied registration configuration.
	options Options
	// service is initialized during registration.
	service *Service
	// mu serializes worker lifecycle state.
	mu sync.Mutex
	// cancel stops owned background work.
	cancel context.CancelFunc
	// done closes after all owned workers exit.
	done chan struct{}
}

// Compile-time assertions keep the plugin lifecycle and route contracts aligned.
var (
	_ plugin.Plugin     = (*Plugin)(nil)
	_ plugin.Shutdowner = (*Plugin)(nil)
	_ web.RouteProvider = (*Plugin)(nil)
)

// New validates options and constructs an optional first-party auth plugin.
func New(options Options) (*Plugin, error) {
	if e := options.validate(); e != nil {
		return nil, e
	}
	return &Plugin{options: cloneOptions(options)}, nil
}

// Name returns the command or plugin registration name.
func (p *Plugin) Name() string { return "auth" }

// Version returns the plugin API version.
func (p *Plugin) Version() string { return "v0.1.0" }

// Dependencies declares required plugins; auth only depends on application services.
func (p *Plugin) Dependencies() []plugin.DependencyDesc { return nil }

// Register binds auth services and registers default SQL migrations and cleanup commands.
func (p *Plugin) Register(ctx context.Context, a *plugin.App) (*plugin.Registration, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	registration := &plugin.Registration{}
	store := p.options.Store
	if store == nil {
		sqlStore, e := NewSQLStore(a.DB, a.Dialect)
		if e != nil {
			return nil, e
		}
		store = sqlStore
		migrations, e := Migrations(a.Dialect)
		if e != nil {
			return nil, e
		}
		registration.Migrations = migrations
	}
	options := p.options
	options.Translator = plugin.Resolve[*i18n.Translator](*a)
	if options.Sessions == nil {
		options.Sessions = plugin.Resolve[*session.Provider](*a)
	}
	options.Events = a.Events
	service, e := NewService(options, store)
	if e != nil {
		return nil, e
	}
	if a.Events != nil {
		if _, err := event.Subscribe[Event](a.Events, event.ListenerOptions{Name: "auth.audit"}, func(ctx context.Context, e Event) error {
			a.Logger.InfoContext(ctx, "authentication event", "event", e.Name, "user_id", e.UserID, "session_id", e.SessionID, "method", e.Method)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("register auth audit listener: %w", err)
		}
	}
	p.service = service
	plugin.Bind[*Service](*a, service)
	plugin.Bind[UserDirectory](*a, service)
	registration.Cmds = []cmd.Command{&cleanupCommand{service}}
	return registration, nil
}

// Boot starts delivery and periodic cleanup workers owned by the plugin.
func (p *Plugin) Boot(ctx context.Context, a *plugin.App) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if p.service == nil {
		return fmt.Errorf("auth: register before boot")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done != nil {
		return nil
	}
	workerCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p.cancel = cancel
	p.done = make(chan struct{})
	go func() {
		defer close(p.done)
		deliveriesDone := make(chan struct{})
		go func() { defer close(deliveriesDone); p.service.RunDelivery(workerCtx) }()
		defer func() { cancel(); <-deliveriesDone }()
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-workerCtx.Done():
				return
			case <-ticker.C:
				cleanupCtx, stop := context.WithTimeout(workerCtx, 30*time.Second)
				e := p.service.Cleanup(cleanupCtx)
				stop()
				if e != nil {
					a.Logger.ErrorContext(workerCtx, "auth cleanup failed", "error", e)
				}
			}
		}
	}()
	return nil
}

// Shutdown cancels workers and waits for completion within the supplied context.
func (p *Plugin) Shutdown(ctx context.Context, _ *plugin.App) error {
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// cleanupCommand exposes auth cleanup through the application command registry.
type cleanupCommand struct {
	// s supplies the authentication cleanup operation.
	s *Service
}

// Name returns the command or plugin registration name.
func (c *cleanupCommand) Name() string { return "cleanup" }

// Run removes expired authentication records.
func (c *cleanupCommand) Run(ctx context.Context, _ *cmd.App) (any, error) {
	return nil, c.s.Cleanup(ctx)
}
