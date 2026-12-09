package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/stretchr/testify/require"
)

// TestAuthEventsCommitBeforePublication verifies replay and rollback do not leak events.
func TestAuthEventsCommitBeforePublication(t *testing.T) {
	bus, err := event.New(event.Options{})
	require.NoError(t, err)
	client := bus.Client("auth")
	f := newFixture(t, func(o *Options) { o.Events = client })
	t.Cleanup(func() { require.NoError(t, bus.Close(context.Background())) })
	var got []Event
	sub, err := event.Subscribe[Event](bus.Client("observer"), event.ListenerOptions{Name: "auth"}, func(ctx context.Context, e Event) error {
		if e.Name == "registered" {
			var users int
			if err := f.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM auth_users WHERE id = ?", e.UserID).Scan(&users); err != nil {
				return err
			}
			if users != 1 {
				return fmt.Errorf("registration was not committed")
			}
		}
		got = append(got, e)
		return nil
	})
	require.NoError(t, err)
	f.register(t, "events@example.com", SessionGuard)
	replayed, err := NewService(f.s.options, replayingRateStore{f.store})
	require.NoError(t, err)
	_, err = replayed.Login(f.ctx, Email, "events@example.com", testPassword, LoginOptions{Guard: BearerGuard, IP: "ip"})
	require.NoError(t, err)
	broken, err := NewService(f.s.options, failingTokenStore{f.store})
	require.NoError(t, err)
	_, err = broken.Login(f.ctx, Email, "events@example.com", testPassword, LoginOptions{Guard: BearerGuard, IP: "ip2"})
	require.ErrorContains(t, err, "injected storage failure")
	require.NoError(t, sub.Flush(t.Context()))
	require.Zero(t, sub.Stats().Errors)
	require.Len(t, got, 2)
	require.Equal(t, "registered", got[0].Name)
	require.Equal(t, "primary_authenticated", got[1].Name)
	encoded, err := json.Marshal(got)
	require.NoError(t, err)
	require.False(t, strings.Contains(string(encoded), testPassword))
	require.False(t, strings.Contains(string(encoded), "events@example.com"))
}
