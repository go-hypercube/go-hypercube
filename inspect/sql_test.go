package inspect

import (
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/mattn/go-sqlite3"
)

// TestSQLHistory exercises the same semantics with each configured database engine.
func TestSQLHistory(t *testing.T) {
	cases := []struct {
		dialect     database.Dialect
		driver, dsn string
	}{
		{database.SQLite, "sqlite3", ":memory:"},
		{database.Postgres, "pgx", os.Getenv("INSPECT_POSTGRES_DSN")},
		{database.MySQL, "mysql", os.Getenv("INSPECT_MYSQL_DSN")},
	}
	for _, tc := range cases {
		t.Run(string(tc.dialect), func(t *testing.T) {
			if tc.dsn == "" {
				t.Skip("set INSPECT_" + string(tc.dialect) + "_DSN to run")
			}
			db, err := sql.Open(tc.driver, tc.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			}()
			db.SetMaxOpenConns(1)
			if err := Migrate(t.Context(), db, tc.dialect); err != nil {
				t.Fatal(err)
			}
			name := "inspect-test-" + time.Now().Format("150405.000000000")
			s, err := NewSQLStore(db, tc.dialect, name, StoreOptions{MaxEntries: 2, Retention: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			for _, id := range []string{"a", "b", "c"} {
				if err := s.Apply(t.Context(), Observation{ID: id, Time: now, Category: "requests", Status: "started", RootID: "root"}); err != nil {
					t.Fatal(err)
				}
				if err := s.Apply(t.Context(), Observation{ID: id, Time: now.Add(time.Second), Category: "requests", Status: "completed", RootID: "root", Data: map[string]string{"field": "value"}}); err != nil {
					t.Fatal(err)
				}
			}
			p, err := s.List(t.Context(), Query{Limit: 1, Related: "root"})
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Entries) != 1 || p.Entries[0].ID != "c" || p.Next == "" {
				t.Fatalf("%+v", p)
			}
			q, err := s.List(t.Context(), Query{Limit: 1, Cursor: p.Next, Search: "value"})
			if err != nil || len(q.Entries) != 1 || q.Entries[0].ID != "b" {
				t.Fatalf("%+v %v", q, err)
			}
			e, err := s.Get(t.Context(), "b")
			if err != nil || e.Incomplete || len(e.Stages) != 2 {
				t.Fatalf("%+v %v", e, err)
			}
			if _, err := s.Get(t.Context(), "a"); !errors.Is(err, ErrNotFound) {
				t.Fatal(err)
			}
			stats, err := s.Stats(t.Context())
			if err != nil || stats.Entries != 2 || stats.Evicted != 1 {
				t.Fatalf("%+v %v", stats, err)
			}
			restarted, _ := NewSQLStore(db, tc.dialect, name, StoreOptions{Retention: time.Hour})
			if _, err := restarted.Get(t.Context(), "b"); err != nil {
				t.Fatal("lost restart history", err)
			}
			isolated, _ := NewSQLStore(db, tc.dialect, name+"-other", StoreOptions{})
			p, err = isolated.List(t.Context(), Query{})
			if err != nil || len(p.Entries) != 0 {
				t.Fatal("application isolation", err)
			}

			ordered, _ := NewSQLStore(db, tc.dialect, name+"-ordering", StoreOptions{})
			for _, o := range []Observation{
				{ID: "late", MaxStages: 1, Category: "requests", Status: "failed", Time: now, Source: "new-source", RootID: "new-root", ActivityID: "late", Error: "failure"},
				{ID: "late", MaxStages: 1, Category: "requests", Status: "started", Time: now.Add(-time.Second), Source: "old-source", RootID: "old-root", ActivityID: "old-activity"},
			} {
				if err := ordered.Apply(t.Context(), o); err != nil {
					t.Fatal(err)
				}
			}
			for _, q := range []Query{{Status: "failed"}, {Source: "new-source"}, {Related: "new-root"}} {
				page, err := ordered.List(t.Context(), q)
				if err != nil || len(page.Entries) != 1 || page.Entries[0].Status != "failed" {
					t.Fatalf("out-of-order indexes %+v: %+v %v", q, page, err)
				}
			}
			stale, err := ordered.List(t.Context(), Query{Status: "started"})
			if err != nil || len(stale.Entries) != 0 {
				t.Fatalf("stale stage indexed %+v %v", stale, err)
			}
			clipped, err := ordered.Stats(t.Context())
			if err != nil || clipped.HistoryTruncated != 1 {
				t.Fatalf("missing SQL truncation diagnostics %+v %v", clipped, err)
			}
			bytesStore, _ := NewSQLStore(db, tc.dialect, name+"-bytes", StoreOptions{MaxBytes: 1})
			if err := bytesStore.Apply(t.Context(), Observation{ID: "too-large", Category: "custom", Status: "completed"}); err != nil {
				t.Fatal(err)
			}
			bytesStats, err := bytesStore.Stats(t.Context())
			if err != nil || bytesStats.Bytes != 0 || bytesStats.Entries != 0 || bytesStats.Evicted != 1 {
				t.Fatalf("byte cap %+v %v", bytesStats, err)
			}
			s.now = func() time.Time { return now.Add(2 * time.Hour) }
			p, err = s.List(t.Context(), Query{})
			if err != nil || len(p.Entries) != 0 {
				t.Fatal("expired visible", err)
			}
			if err := s.Prune(t.Context()); err != nil {
				t.Fatal(err)
			}
			stats, err = s.Stats(t.Context())
			if err != nil || stats.Bytes != 0 || stats.Entries != 0 || stats.Evicted != 3 {
				t.Fatalf("%+v %v", stats, err)
			}
		})
	}
}
