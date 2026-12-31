// Command transactional-outbox demonstrates atomic business changes and job intent.
package main

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/config"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/job"
	"github.com/go-hypercube/go-hypercube/job/payload"
	"github.com/go-hypercube/go-hypercube/outbox"
	memory "github.com/go-hypercube/hypercube-queue-memory"
	_ "github.com/mattn/go-sqlite3"
)

// delivery is an example handler; real handlers must deduplicate their business effects.
type delivery struct{}

// Name identifies this registration.
func (delivery) Name() string { return "deliver" }

// Handle consumes example business data.
func (delivery) Handle(context.Context, *job.App, []byte) error { return nil }

// main bounds startup and owns relay shutdown before releasing dependencies.
func main() {
	if err := run(); err != nil {
		slog.Error("example failed", "err", err)
		os.Exit(1)
	}
}

// run composes the store with caller-owned SQL and queue dependencies.
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := sql.Open("sqlite3", "outbox-example.db?_busy_timeout=5000&_journal_mode=WAL")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	cfg, err := config.NewEnvConfig("")
	if err != nil {
		return err
	}
	masters, err := config.AppKeys(cfg)
	if err != nil {
		return err
	}
	keys, err := masters.Derive("outbox-intent")
	if err != nil {
		return err
	}
	protector, err := payload.FromKeys(keys, false)
	if err != nil {
		return err
	}
	jobKeys, err := masters.Derive("job-payload")
	if err != nil {
		return err
	}
	jobProtector, err := payload.FromKeys(jobKeys, false)
	if err != nil {
		return err
	}
	store, err := outbox.New(db, database.SQLite, "example", protector)
	if err != nil {
		return err
	}
	startup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := store.Migrate(startup); err != nil {
		return err
	}
	if _, err := db.ExecContext(startup, `CREATE TABLE IF NOT EXISTS example_orders (id INTEGER PRIMARY KEY AUTOINCREMENT, reference TEXT NOT NULL UNIQUE)`); err != nil {
		return err
	}
	q := memory.New()
	application, err := app.New(&app.Options{Database: db, DatabaseDialect: database.SQLite, Queue: q, Outbox: store, JobPayloadEncryption: jobProtector, Logger: slog.Default()})
	if err != nil {
		return err
	}
	if err := application.RegisterJob(delivery{}); err != nil {
		return err
	}
	if err := database.WithTx(startup, db, nil, func(ctx context.Context, tx database.DBTX) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO example_orders(reference) VALUES (?)`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		_, err := application.DispatchTx(ctx, tx, "deliver", []byte("order fulfillment"), job.DispatchConfig{})
		return err
	}); err != nil {
		return err
	}
	// This blocking call owns all relay consumers. Run queue workers separately.
	if err := application.RelayOutbox(ctx, outbox.RelayOptions{}); err != nil {
		return err
	}
	shutdown, finish := context.WithTimeout(context.Background(), 5*time.Second)
	defer finish()
	return application.Shutdown(shutdown)
}
