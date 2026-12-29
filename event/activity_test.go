package event_test

import (
	"context"
	"errors"
	"testing"

	"github.com/go-hypercube/go-hypercube/event"
)

// TestActivityPreservesCancellation verifies nesting and detached event correlation.
func TestActivityPreservesCancellation(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	ctx := event.StartActivity(parent)
	child := event.StartActivity(ctx)
	a, b := event.ActivityFrom(ctx), event.ActivityFrom(child)
	if a.ID == "" || a.RootID != a.ID || b.ParentID != a.ID || b.RootID != a.ID {
		t.Fatalf("invalid correlation: %+v %+v", a, b)
	}
	cancel()
	if !errors.Is(child.Err(), context.Canceled) {
		t.Fatal("lost cancellation")
	}
	bus, err := event.New(event.Options{})
	if err != nil {
		t.Fatal(err)
	}
	client := bus.Client("host")
	var got event.Activity
	_, err = client.Observe(event.ListenerOptions{Name: "capture"}, func(_ context.Context, e event.Envelope) error { got = e.Activity; return errors.New("failed") })
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Publish(child, "value"); err != nil {
		t.Fatal(err)
	}
	if err := bus.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got != b {
		t.Fatalf("got %+v want %+v", got, b)
	}
	d := client.Diagnostics()
	if d.Total.Errors != 1 || d.Total.Delivered != 1 || len(d.Listeners) != 0 {
		t.Fatalf("lost lifetime diagnostics: %+v", d)
	}
}
