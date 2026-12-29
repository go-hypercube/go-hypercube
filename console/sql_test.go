package console

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/database"
	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/go-hypercube/go-hypercube/seeder"
	_ "github.com/mattn/go-sqlite3"
)

// sampleSeeder records one row to verify framework seeder history is respected.
type sampleSeeder struct{}

// Name identifies the test seeder.
func (sampleSeeder) Name() string { return "sample" }

// Run inserts one row into the migrated example table.
func (sampleSeeder) Run(ctx context.Context, a *seeder.App) error {
	_, err := a.DB.ExecContext(ctx, "INSERT INTO sample VALUES (1)")
	return err
}

// TestSQLCommands verifies status is read-only and runs preserve migration/seeder semantics.
func TestSQLCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	providerCalls := 0
	options := Options{Stdout: io.Discard, Factory: func(context.Context) (*Application, error) {
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			return nil, err
		}
		a, err := app.New(&app.Options{Logger: slog.Default(), Database: db, DatabaseDialect: database.SQLite})
		if err != nil {
			_ = db.Close()
			return nil, err
		}
		if err = a.RegisterMigration(&migration.Migration{MigrationName: "001", Up: []string{"CREATE TABLE sample (value INTEGER)"}, Down: []string{"DROP TABLE sample"}}); err != nil {
			_ = db.Close()
			return nil, err
		}
		if err = a.RegisterSeeder(sampleSeeder{}); err != nil {
			_ = db.Close()
			return nil, err
		}
		return &Application{App: a, MigrateInfrastructure: func(context.Context) error { providerCalls++; return nil }, Close: func(context.Context) error { return db.Close() }}, nil
	}}
	for _, args := range [][]string{{"migrate", "status"}, {"seed", "status"}} {
		if err := Run(t.Context(), args, options); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var tables int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table'").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 || providerCalls != 0 {
		t.Fatal("status initialized schema")
	}
	for _, args := range [][]string{{"migrate"}, {"seed"}, {"seed"}, {"seed", "--force"}} {
		if err := Run(t.Context(), args, options); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	var rows int
	if err := db.QueryRow("SELECT count(*) FROM sample").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || providerCalls != 1 {
		t.Fatalf("rows %d, provider migrations %d", rows, providerCalls)
	}
	if err := Run(t.Context(), []string{"migrate", "rollback"}, options); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='sample'").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatal("rollback retained table")
	}
}
