package app

import (
	"context"
	"fmt"

	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/go-hypercube/go-hypercube/namespaced"
	"github.com/go-hypercube/go-hypercube/observe"
)

// RegisterCommand registers cmds under the framework's own reserved
// namespace (frameworkDevNamespace), as opposed to a plugin's namespace.
// It is a thin wrapper around registerCommandForNamespace for
// framework-owned commands (e.g. built-in dev/debug commands) rather
// than ones contributed by a plugin.
func (app *App) RegisterCommand(cmds ...cmd.Command) error {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	if err := app.registrationErrorLocked(); err != nil {
		return err
	}
	return app.registerCommandForNamespace(hostAppNamespace, cmds...)
}

// registerCommandForNamespace wraps each of cmds in a cmd.Namespaced
// under namespace and adds them to app.cmds.
//
// If a command with the same (namespace, Name()) is already registered,
// the existing entry is replaced in place rather than appended
// alongside it — the new registration wins. This mirrors
// registerSeederForNamespace: a command is a live piece of behavior, so
// re-registering the same name is treated as an intentional
// replacement (e.g. a plugin overriding a default command), not an
// error.
func (app *App) registerCommandForNamespace(namespace string, cmds ...cmd.Command) error {
	if err := validateRegistrations("command", cmds); err != nil {
		return err
	}

	for _, c := range cmds {
		namespaced := cmd.NewNamespaced(namespace, c)

		replaced := false
		for i, existing := range app.cmds {
			if existing.Namespace == namespace && existing.Item.Name() == c.Name() {
				app.cmds[i] = namespaced
				replaced = true
				break
			}
		}
		if !replaced {
			app.cmds = append(app.cmds, namespaced)
		}
	}
	return nil
}

// RunCommand looks up the command registered under namespace with the
// given cmdName and executes it, wiring up a cmd.App populated with the
// framework's database, cache, storage, and service container — the same
// dependencies a plugin-registered command would receive.
//
// Returns an error if no command matches (namespace, cmdName). Otherwise
// it returns whatever value and error the command's Run method produces,
// letting commands hand back arbitrary results (e.g. a report struct, a
// count, a generated ID) to the caller of RunCommand.
// Optional args are copied into the command scope and exposed through cmd.App.Args.
func (app *App) RunCommand(ctx context.Context, namespace, cmdName string, args ...string) (result any, err error) {
	action := observation.BeginInstrumented(ctx, app.eventClient(namespace), app.instrumentation, observe.Operation{Component: "command", Name: cmdName, Kind: observe.KindInternal, Namespace: namespace}, "run", func(op event.Operation) any { return cmd.Event{Operation: op, Namespace: namespace, Name: cmdName} })
	ctx = action.Context(ctx)
	defer action.End(ctx, &err)
	if err := app.executionError(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	app.stateMu.Lock()
	command, ok := app.cmds.Get(namespace, cmdName)
	app.stateMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("command %q not found in namespace %q", cmdName, namespace)
	}
	return command.Run(ctx, cmd.NewAppForCmd(
		&cmd.Options{
			Args:            args,
			Cmd:             command,
			Events:          app.eventClient(namespace),
			Database:        app.database,
			DatabaseDialect: app.Dialect(),
			Cache:           app.cache,
			Logger:          app.logger.With("namespace", namespace, "command", command.Name()),
			Container:       app.services,
			Storage:         app.storage,
		},
	))
}

// Commands returns a detached snapshot of all registered commands.
func (app *App) Commands() namespaced.NamespacedSlice[cmd.Command] {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	return snapshotEntries(app.cmds)
}
