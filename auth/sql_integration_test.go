package auth

import (
	"context"
	"database/sql"
	"flag"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-hypercube/go-hypercube/database"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
)

var (
	postgresDSN = flag.String("postgres-dsn", os.Getenv("POSTGRES_DSN"), "dedicated PostgreSQL test database")
	mysqlDSN    = flag.String("mysql-dsn", os.Getenv("MYSQL_DSN"), "dedicated MySQL test database")
)

func TestSQLIntegration(t *testing.T) {
	for _, test := range []struct {
		name, driver, dsn string
		dialect           database.Dialect
	}{
		{"postgres", "pgx", *postgresDSN, database.Postgres},
		{"mysql", "mysql", *mysqlDSN, database.MySQL},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.dsn == "" {
				t.Skip("set database test DSN to run")
			}
			db, e := sql.Open(test.driver, test.dsn)
			must(t, e)
			t.Cleanup(func() { _ = db.Close() })
			db.SetMaxOpenConns(12)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			must(t, db.PingContext(ctx))
			// Never drop preexisting auth data. Record ownership only after each CREATE
			// succeeds, including partial-migration cleanup on a failing test.
			rows, e := db.QueryContext(ctx, "SELECT id FROM auth_users LIMIT 1")
			if e == nil {
				rows.Close()
				t.Fatal("auth_users already exists; use a database without auth tables")
			}
			migrations, e := Migrations(test.dialect)
			must(t, e)
			created := []string{}
			t.Cleanup(func() {
				cleanupCtx, stop := context.WithTimeout(context.Background(), 15*time.Second)
				defer stop()
				for i := len(created) - 1; i >= 0; i-- {
					if _, e := db.ExecContext(cleanupCtx, "DROP TABLE "+created[i]); e != nil {
						t.Errorf("clean up owned table %s: %v", created[i], e)
					}
				}
			})
			// Close must run after registered cleanup, not at this function's return.
			for _, m := range migrations {
				for _, statement := range m.Up {
					_, e = db.ExecContext(ctx, statement)
					must(t, e)
					if strings.HasPrefix(statement, "CREATE TABLE ") {
						created = append(created, strings.Fields(statement)[2])
					}
				}
			}
			store, e := NewSQLStore(db, test.dialect)
			must(t, e)
			t.Run("repository", func(t *testing.T) { exerciseSQLRepository(t, store) })
			t.Run("rate limiter", func(t *testing.T) { exerciseAuthSQLRateLimits(t, store) })
			clock := &testClock{}
			clock.micros.Store(time.Now().UnixMicro())
			messages := make(chan Message, 64)
			options := DefaultOptions()
			options.Phone = true
			options.MFA = MFAOptional
			options.Clock = clock.Now
			options.NewRateLimiter = memoryRateLimiterFactory(clock.Now)
			options.Hasher = fastHasher{}
			options.Keys = map[string][]byte{"test": []byte(strings.Repeat("k", 32))}
			options.ActiveKey = "test"
			options.Sender = SenderFunc(func(_ context.Context, m Message) error { messages <- m; return nil })
			service, e := NewService(options, store)
			must(t, e)
			workersCtx, stop := context.WithCancel(context.Background())
			workersDone := make(chan struct{})
			go func() { defer close(workersDone); service.RunDelivery(workersCtx) }()
			t.Cleanup(func() { stop(); <-workersDone })
			f := &fixture{service, db, store, clock, messages, ctx}
			initial := f.register(t, "database@example.com", BearerGuard)
			p, e := service.AuthenticateToken(f.ctx, initial.Tokens.AccessToken)
			must(t, e)
			if p.UserID != initial.Principal.UserID {
				t.Fatal("incorrect principal")
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			var success atomic.Int32
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, e := service.Refresh(f.ctx, initial.Tokens.RefreshToken)
					if e == nil {
						success.Add(1)
					} else {
						checkError(t, e, ErrUnauthenticated)
					}
				}()
			}
			close(start)
			wg.Wait()
			if success.Load() != 1 {
				t.Fatalf("refresh successes: %d", success.Load())
			}
			_, e = service.AuthenticateToken(f.ctx, initial.Tokens.AccessToken)
			checkError(t, e, ErrUnauthenticated)
			login, e := service.Login(f.ctx, Email, "database@example.com", testPassword, LoginOptions{Guard: SessionGuard, IP: "login-ip"})
			must(t, e)
			change, e := service.BeginIdentifierChange(f.ctx, *login.Principal, Phone, "+14155550123", "")
			must(t, e)
			message := f.message(t)
			must(t, service.CompleteIdentifierChange(f.ctx, *login.Principal, change, message.Code))
			phone, e := service.Login(f.ctx, Phone, "+14155550123", testPassword, LoginOptions{Guard: SessionGuard, IP: "phone-ip"})
			must(t, e)
			if phone.Principal.UserID != p.UserID {
				t.Fatal("identifier split")
			}
			// Shared recovery attempts must remain bounded across different connections.
			clock.Advance(time.Minute)
			token, e := service.BeginPasswordReset(f.ctx, Phone, "+14155550123", "reset-ip")
			must(t, e)
			message = f.message(t)
			for i := 0; i < 5; i++ {
				checkError(t, service.ResetPassword(f.ctx, token, "wrong", "a replacement long password"), ErrInvalidChallenge)
			}
			checkError(t, service.ResetPassword(f.ctx, token, message.Code, "a replacement long password"), ErrInvalidChallenge)
			clock.Advance(31 * 24 * time.Hour)
			must(t, service.Cleanup(f.ctx))
			for _, m := range migrations {
				for _, statement := range m.Down {
					_, e = db.ExecContext(f.ctx, statement)
					must(t, e)
				}
			}
			created = nil
			// Verify repeatable fresh installation and rollback on each dialect.
			for _, m := range migrations {
				for _, statement := range m.Up {
					_, e = db.ExecContext(f.ctx, statement)
					must(t, e)
					if strings.HasPrefix(statement, "CREATE TABLE ") {
						created = append(created, strings.Fields(statement)[2])
					}
				}
			}
		})
	}
}
