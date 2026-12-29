package app

import (
	"context"
	"log/slog"
	"testing"

	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/event"
)

// activityCommand captures the execution scope supplied to a command.
type activityCommand struct{ activity event.Activity }

// Name identifies the regression command.
func (*activityCommand) Name() string { return "activity" }

// Run captures execution metadata without consuming command arguments.
func (c *activityCommand) Run(ctx context.Context, _ *cmd.App) (any, error) {
	c.activity = event.ActivityFrom(ctx)
	return nil, nil
}

// TestCommandActivity establishes a nested scope without losing parent cancellation.
func TestCommandActivity(t *testing.T) {
	a, err := New(&Options{Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := a.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	c := &activityCommand{}
	if err := a.RegisterCommand(c); err != nil {
		t.Fatal(err)
	}
	ctx := event.StartActivity(t.Context())
	parent := event.ActivityFrom(ctx)
	if _, err := a.RunCommand(ctx, hostAppNamespace, "activity"); err != nil {
		t.Fatal(err)
	}
	if c.activity.ID == "" || c.activity.ID == parent.ID || c.activity.ParentID != parent.ID || c.activity.RootID != parent.RootID {
		t.Fatalf("scope %+v parent %+v", c.activity, parent)
	}
}
