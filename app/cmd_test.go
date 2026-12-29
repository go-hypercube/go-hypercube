package app

import (
	"context"
	"testing"

	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---- registerCommandForNamespace override behavior ----

func TestRegisterCommandForNamespace_OverridesExistingByName(t *testing.T) {
	t.Run("re-registering the same (namespace, name) replaces in place", func(t *testing.T) {
		app := &App{}
		original := &fakeCommand{name: "seed"}
		replacement := &fakeCommand{name: "seed"}

		require.NoError(t, app.registerCommandForNamespace("auth", original))
		require.NoError(t, app.registerCommandForNamespace("auth", replacement))

		got := app.cmds
		require.Len(t, got, 1)
		assert.Same(t, replacement, got[0].Item)
	})

	t.Run("replacement preserves original position", func(t *testing.T) {
		app := &App{}
		c1 := &fakeCommand{name: "a"}
		c2 := &fakeCommand{name: "b"}
		c3 := &fakeCommand{name: "c"}
		require.NoError(t, app.registerCommandForNamespace("auth", c1, c2, c3))

		replacement := &fakeCommand{name: "b"}
		require.NoError(t, app.registerCommandForNamespace("auth", replacement))

		got := app.cmds
		require.Len(t, got, 3)
		assert.Same(t, c1, got[0].Item)
		assert.Same(t, replacement, got[1].Item)
		assert.Same(t, c3, got[2].Item)
	})

	t.Run("same name in a different namespace is unaffected", func(t *testing.T) {
		app := &App{}
		authCmd := &fakeCommand{name: "init"}
		billingCmd := &fakeCommand{name: "init"}

		require.NoError(t, app.registerCommandForNamespace("auth", authCmd))
		require.NoError(t, app.registerCommandForNamespace("billing", billingCmd))

		got := app.cmds
		require.Len(t, got, 2)
	})
}

type contextCommand struct {
	run func(context.Context) (any, error)
}

func (contextCommand) Name() string                                       { return "context" }
func (c contextCommand) Run(ctx context.Context, _ *cmd.App) (any, error) { return c.run(ctx) }

func TestRunCommandContext(t *testing.T) {
	app, _ := newMockApp(t, "postgres")
	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "value")
	require.NoError(t, app.RegisterCommand(contextCommand{run: func(got context.Context) (any, error) {
		require.Equal(t, ctx.Done(), got.Done())
		require.Equal(t, ctx.Err(), got.Err())
		return got.Value(key{}), nil
	}}))
	result, err := app.RunCommand(ctx, "owner", "context")
	require.NoError(t, err)
	require.Equal(t, "value", result)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = app.RunCommand(canceled, "owner", "context")
	require.ErrorIs(t, err, context.Canceled)
}

// argumentCommand checks that command arguments are per-invocation snapshots.
type argumentCommand struct{}

func (argumentCommand) Name() string { return "arguments" }

func (argumentCommand) Run(_ context.Context, scope *cmd.App) (any, error) {
	arguments := scope.Args()
	if len(arguments) > 0 {
		arguments[0] = "changed"
	}
	return scope.Args(), nil
}

func TestRunCommandArgumentsAreDetached(t *testing.T) {
	a, _ := newMockApp(t, "postgres")
	require.NoError(t, a.RegisterCommand(argumentCommand{}))
	arguments := []string{"--user", "user-1"}
	result, err := a.RunCommand(t.Context(), "owner", "arguments", arguments...)
	require.NoError(t, err)
	require.Equal(t, []string{"--user", "user-1"}, result)
	require.Equal(t, []string{"--user", "user-1"}, arguments)
	result, err = a.RunCommand(t.Context(), "owner", "arguments")
	require.NoError(t, err)
	require.Empty(t, result)
}
