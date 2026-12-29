package event

import (
	"context"
	"crypto/rand"
)

// Activity is immutable correlation metadata; it never contains application data.
type Activity struct {
	// ID identifies this execution scope.
	ID string
	// ParentID identifies its immediate caller, if observed locally.
	ParentID string
	// RootID identifies the outermost execution scope.
	RootID string
}

// activityKey keeps execution metadata separate from application context values.
type activityKey struct{}

// suppressionKey marks internal observation work to avoid collection feedback.
type suppressionKey struct{}

// StartActivity creates a child execution scope, preserving cancellation and values.
func StartActivity(ctx context.Context) context.Context {
	parent := ActivityFrom(ctx)
	a := Activity{ID: rand.Text(), ParentID: parent.ID, RootID: parent.RootID}
	if a.RootID == "" {
		a.RootID = a.ID
	}
	return context.WithValue(ctx, activityKey{}, a)
}

// ActivityFrom returns the immutable execution identity, or its zero value.
func ActivityFrom(ctx context.Context) Activity {
	a, _ := ctx.Value(activityKey{}).(Activity)
	return a
}

// Suppress marks work that inspectors must ignore while preserving cancellation.
func Suppress(ctx context.Context) context.Context {
	return context.WithValue(ctx, suppressionKey{}, true)
}

// Suppressed reports whether work belongs to the observation infrastructure.
func Suppressed(ctx context.Context) bool { v, _ := ctx.Value(suppressionKey{}).(bool); return v }

// WithActivity associates an explicit immutable identity with an execution context.
// Callers should use generated, nonsecret identities and preserve RootID when nesting.
func WithActivity(ctx context.Context, a Activity) context.Context {
	return context.WithValue(ctx, activityKey{}, a)
}
