package outbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/queue"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
)

// pushQueue scripts one-message enqueue outcomes without a broker dependency.
type pushQueue struct {
	// Queue supplies unused transport methods.
	queue.Queue
	// push captures or rejects each publish.
	push func(context.Context, *queue.Message) error
}

// Push delegates to the scripted handoff.
func (q pushQueue) Push(ctx context.Context, msgs ...*queue.Message) error {
	return q.push(ctx, msgs[0])
}

// put commits an intent through the public transaction boundary.
func put(t *testing.T, s *Store, db *sql.DB, id string) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, s.Add(t.Context(), tx, &queue.Message{ID: id, QueueName: "jobs", Namespace: "test", JobName: "send", Payload: []byte("PRIVATE"), Extra: []byte{}}))
	require.NoError(t, tx.Commit())
}

// relayOptions supplies defaults for deterministic single-step tests.
func relayOptions(t *testing.T) RelayOptions {
	t.Helper()
	o := RelayOptions{ErrorHandler: func(error) {}}
	require.NoError(t, o.defaults())
	return o
}

// recoveryContract tests persistence, ownership fencing, uncertain acceptance, and cleanup.
func recoveryContract(t *testing.T, s *Store, db *sql.DB) {
	t.Helper()
	o := relayOptions(t)
	put(t, s, db, "one")
	c, err := s.claim(t.Context(), o)
	require.NoError(t, err)
	_, err = s.claim(t.Context(), o)
	require.ErrorIs(t, err, sql.ErrNoRows)
	// Simulate process death by expiring its persisted lease, without wall-clock sleeps.
	_, err = db.ExecContext(t.Context(), s.dialect.Bind(`UPDATE hypercube_outbox SET lease_until=0 WHERE scope=?`), s.scope)
	require.NoError(t, err)
	replacement, err := s.claim(t.Context(), o)
	require.NoError(t, err)
	require.ErrorIs(t, s.settle(t.Context(), c, "sent", "", 0), ErrLeaseLost)
	var published string
	s.deliver(t.Context(), pushQueue{push: func(_ context.Context, m *queue.Message) error {
		published = m.ID
		require.Empty(t, m.Extra)
		require.NotNil(t, m.Extra)
		return context.DeadlineExceeded
	}}, replacement, o)
	r, err := s.Lookup(t.Context(), "one")
	require.NoError(t, err)
	require.Equal(t, "pending", r.State)
	_, err = db.ExecContext(t.Context(), s.dialect.Bind(`UPDATE hypercube_outbox SET next_at=0 WHERE scope=?`), s.scope)
	require.NoError(t, err)
	c, err = s.claim(t.Context(), o)
	require.NoError(t, err)
	s.deliver(t.Context(), pushQueue{push: func(_ context.Context, m *queue.Message) error {
		require.Equal(t, published, m.ID)
		return &queue.BatchError{Failed: []queue.ItemError{{Index: 0, Msg: m, Err: queue.ErrAlreadyExists}}}
	}}, c, o)
	r, err = s.Lookup(t.Context(), "one")
	require.NoError(t, err)
	require.Equal(t, "sent", r.State)
	stats, err := s.Stats(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, stats.Sent)
	n, err := s.PruneSent(t.Context(), time.Now().Add(time.Hour), 1)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	put(t, s, db, "blocked")
	_, err = db.ExecContext(t.Context(), s.dialect.Bind(`UPDATE hypercube_outbox SET intent=? WHERE scope=? AND message_id=?`), []byte("corrupt"), s.scope, "blocked")
	require.NoError(t, err)
	c, err = s.claim(t.Context(), o)
	require.NoError(t, err)
	s.deliver(t.Context(), pushQueue{push: func(context.Context, *queue.Message) error { t.Fatal("published corrupt intent"); return nil }}, c, o)
	r, err = s.Lookup(t.Context(), "blocked")
	require.NoError(t, err)
	require.Equal(t, "blocked", r.State)
	require.NoError(t, s.Retry(t.Context(), "blocked"))
	n, err = s.PruneSent(t.Context(), time.Now().Add(time.Hour), 100)
	require.NoError(t, err)
	require.Zero(t, n)
}

// TestRecovery exercises recovery and duplicate acceptance on SQLite.
func TestRecovery(t *testing.T) { s, db := testStore(t); recoveryContract(t, s, db) }

// TestLiveOutbox applies the same recovery contract to configured SQL servers.
func TestLiveOutbox(t *testing.T) {
	for _, tc := range []struct {
		// env selects the live connection string.
		env string
		// driver is registered by the integration driver imports.
		driver string
		// dialect selects SQL syntax.
		dialect database.Dialect
	}{{"POSTGRES_DSN", "pgx", database.Postgres}, {"MYSQL_DSN", "mysql", database.MySQL}} {
		t.Run(tc.env, func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if dsn == "" {
				t.Skip("set " + tc.env)
			}
			db, err := sql.Open(tc.driver, dsn)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			require.NoError(t, db.PingContext(ctx))
			p, err := payload.New(payload.Options{ActiveKeyID: "a", Keys: map[string][]byte{"a": make([]byte, 32)}})
			require.NoError(t, err)
			s, err := New(db, tc.dialect, fmt.Sprintf("test-%d", time.Now().UnixNano()), p)
			require.NoError(t, err)
			require.NoError(t, s.Migrate(ctx))
			require.NoError(t, s.Migrate(ctx))
			t.Cleanup(func() {
				_, err := db.ExecContext(context.Background(), s.dialect.Bind(`DELETE FROM hypercube_outbox WHERE scope=?`), s.scope)
				require.NoError(t, err)
			})
			recoveryContract(t, s, db)
			_, err = db.ExecContext(t.Context(), s.dialect.Bind(`DELETE FROM hypercube_outbox WHERE scope=?`), s.scope)
			require.NoError(t, err)
			ownershipContract(t, s, db)
		})
	}
}

// TestRelayCancellation waits for every consumer and retains unacknowledged work.
func TestRelayCancellation(t *testing.T) {
	s, db := testStore(t)
	put(t, s, db, "cancel")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- s.Relay(ctx, pushQueue{push: func(ctx context.Context, _ *queue.Message) error { close(entered); <-ctx.Done(); return ctx.Err() }}, RelayOptions{Concurrency: 2, ErrorHandler: func(error) {}})
	}()
	<-entered
	cancel()
	require.NoError(t, <-finished)
	r, err := s.Lookup(t.Context(), "cancel")
	require.NoError(t, err)
	require.Equal(t, "pending", r.State)
}

// TestConcurrentClaims prevents simultaneous ownership of any unexpired record.
func TestConcurrentClaims(t *testing.T) {
	s, db := testStore(t)
	for i := range 12 {
		put(t, s, db, fmt.Sprint(i))
	}
	o := relayOptions(t)
	var wg sync.WaitGroup
	ids := make(chan string, 12)
	errs := make(chan error, 12)
	for range 12 {
		wg.Go(func() {
			c, err := s.claim(t.Context(), o)
			if err != nil {
				errs <- err
			} else {
				ids <- c.publicID
			}
		})
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	seen := map[string]bool{}
	for id := range ids {
		require.False(t, seen[id])
		seen[id] = true
	}
	require.Len(t, seen, 12)
}

// TestIntentRotationAndBinding keeps old records readable while rejecting substitutions.
func TestIntentRotationAndBinding(t *testing.T) {
	s, db := testStore(t)
	put(t, s, db, "old")
	old := s.protector
	keyB := make([]byte, 32)
	keyB[0] = 1
	p, err := payload.New(payload.Options{ActiveKeyID: "b", Keys: map[string][]byte{"a": make([]byte, 32), "b": keyB}})
	require.NoError(t, err)
	s.protector = p
	put(t, s, db, "new")
	var b []byte
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT intent FROM hypercube_outbox WHERE message_id='old'`).Scan(&b))
	_, err = p.OpenIntent(t.Context(), s.scope, "old", b)
	require.NoError(t, err)
	_, err = p.OpenIntent(t.Context(), "different", "old", b)
	require.ErrorIs(t, err, payload.ErrAuthentication)
	_, err = p.OpenIntent(t.Context(), s.scope, "new", b)
	require.ErrorIs(t, err, payload.ErrAuthentication)
	_, err = old.Open(t.Context(), payload.Metadata{MessageID: "old", QueueName: s.scope, JobName: "intent-v1"}, b)
	require.ErrorIs(t, err, payload.ErrAuthentication)
	missing, err := payload.New(payload.Options{ActiveKeyID: "b", Keys: map[string][]byte{"b": keyB}})
	require.NoError(t, err)
	s.protector = missing
	c, err := s.claim(t.Context(), relayOptions(t))
	require.NoError(t, err)
	s.deliver(t.Context(), pushQueue{push: func(context.Context, *queue.Message) error { t.Fatal("missing key published"); return nil }}, c, relayOptions(t))
	r, err := s.Lookup(t.Context(), "old")
	require.NoError(t, err)
	require.Equal(t, "unknown_key", r.Reason)
	s.protector = p
	require.NoError(t, s.Retry(t.Context(), "old"))
}

// TestBackoffAndDuplicate validates bounded retries and exact item attribution.
func TestBackoffAndDuplicate(t *testing.T) {
	o := relayOptions(t)
	require.Equal(t, o.RetryMax, backoff(100000, o))
	m := &queue.Message{}
	require.False(t, duplicate(errors.New("uncertain"), m))
	require.False(t, duplicate(&queue.BatchError{Failed: []queue.ItemError{{Index: 1, Msg: m, Err: queue.ErrAlreadyExists}}}, m))
}

// TestOpaqueRouting preserves byte-exact authenticated routing through the snapshot.
func TestOpaqueRouting(t *testing.T) {
	s, db := testStore(t)
	msg := &queue.Message{ID: "opaque", QueueName: "queue\xff", Namespace: "plugin\xfe", JobName: "job\xfd", Payload: []byte{}, Extra: nil}
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, s.Add(t.Context(), tx, msg))
	require.NoError(t, tx.Commit())
	o := relayOptions(t)
	c, err := s.claim(t.Context(), o)
	require.NoError(t, err)
	s.deliver(t.Context(), pushQueue{push: func(_ context.Context, got *queue.Message) error { require.Equal(t, *msg, *got); return nil }}, c, o)
	r, err := s.Lookup(t.Context(), msg.ID)
	require.NoError(t, err)
	require.Equal(t, "sent", r.State)
}

// ownershipContract tests simultaneous clients and isolation from uncommitted intent.
func ownershipContract(t *testing.T, s *Store, db *sql.DB) {
	t.Helper()
	o := relayOptions(t)
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, s.Add(t.Context(), tx, &queue.Message{ID: "uncommitted", QueueName: "jobs", JobName: "send"}))
	// A separate connection must never publish this uncommitted insert.
	_, err = s.claim(t.Context(), o)
	require.ErrorIs(t, err, sql.ErrNoRows)
	require.NoError(t, tx.Rollback())
	for i := range 8 {
		put(t, s, db, fmt.Sprintf("concurrent-%d", i))
	}
	var wg sync.WaitGroup
	results := make(chan claim, 8)
	failures := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			c, e := s.claim(t.Context(), o)
			if e != nil {
				failures <- e
			} else {
				results <- c
			}
		})
	}
	wg.Wait()
	close(results)
	close(failures)
	for err := range failures {
		require.NoError(t, err)
	}
	seen := map[string]bool{}
	for c := range results {
		require.False(t, seen[c.publicID])
		seen[c.publicID] = true
		require.NoError(t, s.settle(t.Context(), c, "sent", "", 0))
	}
	require.Len(t, seen, 8)
}

// TestConsumedBeforeRetry demonstrates the unavoidable duplicate-execution window.
func TestConsumedBeforeRetry(t *testing.T) {
	s, db := testStore(t)
	put(t, s, db, "accepted")
	o := relayOptions(t)
	var ids []string
	q := pushQueue{push: func(_ context.Context, msg *queue.Message) error {
		ids = append(ids, msg.ID)
		if len(ids) == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}}
	c, err := s.claim(t.Context(), o)
	require.NoError(t, err)
	s.deliver(t.Context(), q, c, o)
	// The first message was consumed and removed; the queue has no ID tombstone.
	_, err = db.ExecContext(t.Context(), `UPDATE hypercube_outbox SET next_at=0`)
	require.NoError(t, err)
	c, err = s.claim(t.Context(), o)
	require.NoError(t, err)
	s.deliver(t.Context(), q, c, o)
	require.Equal(t, []string{"accepted", "accepted"}, ids)
	r, err := s.Lookup(t.Context(), "accepted")
	require.NoError(t, err)
	require.Equal(t, "sent", r.State)
}

// TestSafeDiagnosticsAndPanic retains encrypted intent without exposing collaborator data.
func TestSafeDiagnosticsAndPanic(t *testing.T) {
	for _, panics := range []bool{false, true} {
		t.Run(fmt.Sprint(panics), func(t *testing.T) {
			s, db := testStore(t)
			put(t, s, db, "private")
			o := relayOptions(t)
			o.ErrorHandler = func(err error) { require.NotContains(t, err.Error(), "PRIVATE") }
			c, err := s.claim(t.Context(), o)
			require.NoError(t, err)
			s.deliver(t.Context(), pushQueue{push: func(context.Context, *queue.Message) error {
				if panics {
					panic("PRIVATE_PANIC")
				}
				return errors.New("PRIVATE_ERROR")
			}}, c, o)
			r, err := s.Lookup(t.Context(), "private")
			require.NoError(t, err)
			require.Equal(t, "pending", r.State)
			require.NotContains(t, r.Reason, "PRIVATE")
		})
	}
}

// TestNotificationsFollowSettlement distinguishes acceptance from durable sent state.
func TestNotificationsFollowSettlement(t *testing.T) {
	s, db := testStore(t)
	put(t, s, db, "events")
	o := relayOptions(t)
	var phases []string
	o.Observer = func(ctx context.Context, n Notification) {
		phases = append(phases, n.Phase)
		require.Equal(t, "events", n.MessageID)
		require.NotEmpty(t, n.ID)
		if n.Phase == "accepted" {
			r, err := s.Lookup(ctx, n.MessageID)
			require.NoError(t, err)
			require.Equal(t, "leased", r.State)
		}
		if n.Phase == "sent" {
			r, err := s.Lookup(ctx, n.MessageID)
			require.NoError(t, err)
			require.Equal(t, "sent", r.State)
		}
	}
	c, err := s.claim(t.Context(), o)
	require.NoError(t, err)
	s.deliver(t.Context(), pushQueue{push: func(context.Context, *queue.Message) error { return nil }}, c, o)
	require.Equal(t, []string{"claimed", "accepted", "sent"}, phases)
}

// TestObserverPanicCannotChangeDelivery protects state from diagnostic callbacks.
func TestObserverPanicCannotChangeDelivery(t *testing.T) {
	s, db := testStore(t)
	put(t, s, db, "observer")
	o := relayOptions(t)
	o.Observer = func(context.Context, Notification) { panic("PRIVATE") }
	c, err := s.claim(t.Context(), o)
	require.NoError(t, err)
	s.deliver(t.Context(), pushQueue{push: func(context.Context, *queue.Message) error { return nil }}, c, o)
	r, err := s.Lookup(t.Context(), "observer")
	require.NoError(t, err)
	require.Equal(t, "sent", r.State)
}

// TestBlockedAttemptIdentity covers failure correlation before any intent can be decoded.
func TestBlockedAttemptIdentity(t *testing.T) {
	s, db := testStore(t)
	put(t, s, db, "bad")
	_, err := db.ExecContext(t.Context(), `UPDATE hypercube_outbox SET intent=?`, []byte("bad"))
	require.NoError(t, err)
	ctx := event.WithActivity(t.Context(), event.Activity{ID: "relay", RootID: "relay"})
	o := relayOptions(t)
	var blocked bool
	o.Observer = func(ctx context.Context, n Notification) {
		require.Equal(t, n.ID, event.ActivityFrom(ctx).ID)
		require.Equal(t, "relay", event.ActivityFrom(ctx).ParentID)
		if n.Phase == "blocked" {
			blocked = true
			require.Equal(t, "invalid_intent", n.Error)
		}
	}
	c, err := s.claim(ctx, o)
	require.NoError(t, err)
	s.deliver(ctx, pushQueue{push: func(context.Context, *queue.Message) error { t.Fatal("invalid publish"); return nil }}, c, o)
	require.True(t, blocked)
}
