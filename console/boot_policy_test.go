package console

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/plugin"
	"github.com/stretchr/testify/require"
)

// maintenanceCommand is a setup-only administrative operation.
type maintenanceCommand struct{}

// Name identifies the fixture.
func (maintenanceCommand) Name() string { return "maintenance" }

// RequiresBoot explicitly disables background startup.
func (maintenanceCommand) RequiresBoot() bool { return false }

// Run returns an empty confirmed result.
func (maintenanceCommand) Run(context.Context, *cmd.App) (any, error) { return nil, nil }

// bootFixture observes plugin startup for command policy tests.
type bootFixture struct{ booted *bool }

// Name identifies the fixture namespace.
func (bootFixture) Name() string { return "fixture" }

// Version identifies its registration version.
func (bootFixture) Version() string { return "v1.0.0" }

// Dependencies requires no other plugins.
func (bootFixture) Dependencies() []plugin.DependencyDesc { return nil }

// Register returns no additional components.
func (bootFixture) Register(context.Context, *plugin.App) (*plugin.Registration, error) {
	return &plugin.Registration{}, nil
}

// Boot records background startup.
func (p bootFixture) Boot(context.Context, *plugin.App) error { *p.booted = true; return nil }

// TestCommandBootPolicy keeps maintenance setup-only and ordinary commands booted.
func TestCommandBootPolicy(t *testing.T) {
	for _, maintenance := range []bool{true, false} {
		t.Run(map[bool]string{true: "maintenance", false: "ordinary"}[maintenance], func(t *testing.T) {
			booted := false
			name := "echo"
			if maintenance {
				name = "maintenance"
			}
			err := Run(t.Context(), []string{"command", "run", name}, Options{Factory: func(context.Context) (*Application, error) {
				a, e := app.New(&app.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
				if e != nil {
					return nil, e
				}
				if e = a.UsePlugin(bootFixture{&booted}); e != nil {
					return nil, e
				}
				if e = a.RegisterCommand(maintenanceCommand{}, echoCommand{}); e != nil {
					return nil, e
				}
				return &Application{App: a}, nil
			}})
			require.NoError(t, err)
			require.Equal(t, !maintenance, booted)
		})
	}
}

// partialReport contains only confirmed maintenance counters.
type partialReport struct {
	// Updated counts committed fixture operations.
	Updated int
}

// PartialResult opts the safe report into error-path output.
func (partialReport) PartialResult() {}

// failingMaintenance returns a partially completed result for output tests.
type failingMaintenance struct {
	// safe selects a report safe for console output.
	safe bool
}

// Name identifies the test command.
func (failingMaintenance) Name() string { return "partial" }

// RequiresBoot keeps the administrative fixture setup-only.
func (failingMaintenance) RequiresBoot() bool { return false }

// Run returns a partial safe count or sensitive arbitrary result with the same error.
func (c failingMaintenance) Run(context.Context, *cmd.App) (any, error) {
	if c.safe {
		return partialReport{Updated: 1}, context.Canceled
	}
	return "PRIVATE", context.Canceled
}

// TestPartialCommandResult requires explicit opt-in before output on a failed command.
func TestPartialCommandResult(t *testing.T) {
	for _, safe := range []bool{true, false} {
		var out bytes.Buffer
		err := Run(t.Context(), []string{"command", "run", "partial"}, Options{Stdout: &out, Factory: func(context.Context) (*Application, error) {
			a, e := app.New(&app.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
			if e != nil {
				return nil, e
			}
			if e = a.RegisterCommand(failingMaintenance{safe: safe}); e != nil {
				return nil, e
			}
			return &Application{App: a}, nil
		}})
		require.True(t, errors.Is(err, context.Canceled))
		require.NotContains(t, out.String(), "PRIVATE")
		if safe {
			require.JSONEq(t, `{"Updated":1}`, out.String())
		} else {
			require.Empty(t, out.String())
		}
	}
}
