package console

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/go-hypercube/go-hypercube/app"
	cmdscope "github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/web"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
)

// echoCommand records arguments through the public command scope.
type echoCommand struct{}

// Name identifies the test command.
func (echoCommand) Name() string { return "echo" }

// Run returns a detached argument list.
func (echoCommand) Run(_ context.Context, scope *cmdscope.App) (any, error) { return scope.Args(), nil }

// TestParseBeforeFactory verifies invalid commands and help acquire no resources.
func TestParseBeforeFactory(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"migrate", "--help"}, {"command", "run", "--help"}, {"worker"}, {"migrate", "rollback", "--steps", "0"}, {"unknown"}, {"command", "invalid"}, {"seed", "status", "--force"}} {
		t.Run(args[0]+string(rune(len(args))), func(t *testing.T) {
			called := false
			err := Run(t.Context(), args, Options{Factory: func(context.Context) (*Application, error) { called = true; return nil, nil }})
			if called {
				t.Fatal("factory called")
			}
			if args[len(args)-1] != "--help" && !errors.Is(err, ErrUsage) {
				t.Fatalf("want usage, got %v", err)
			}
		})
	}
}

// TestCommandAndCleanup verifies scope arguments, registry snapshots, and ownership.
func TestCommandAndCleanup(t *testing.T) {
	var out bytes.Buffer
	closed := false
	err := Run(t.Context(), []string{"command", "run", "echo", "--", "one", "--two"}, Options{Stdout: &out, Factory: func(context.Context) (*Application, error) {
		a, e := app.New(&app.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if e != nil {
			return nil, e
		}
		if e = a.RegisterCommand(echoCommand{}); e != nil {
			return nil, e
		}
		snapshot := a.Commands()
		snapshot[0].Namespace = "changed"
		if a.Commands()[0].Namespace != "owner" {
			t.Fatal("snapshot aliases registry")
		}
		return &Application{App: a, Close: func(context.Context) error { closed = true; return nil }}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !closed || out.String() != "[\"one\",\"--two\"]\n" {
		t.Fatalf("closed %v, output %q", closed, out.String())
	}
}

// TestRoutesPreparesWithoutListening verifies the web path and deterministic output.
func TestRoutesPreparesWithoutListening(t *testing.T) {
	var out bytes.Buffer
	err := Run(t.Context(), []string{"routes", "--json"}, Options{Stdout: &out, Factory: func(context.Context) (*Application, error) {
		cache := memorycache.New()
		a, e := app.New(&app.Options{Cache: cache, Logger: slog.Default()})
		if e != nil {
			_ = cache.Shutdown(t.Context())
			return nil, e
		}
		return &Application{App: a, Close: cache.Shutdown, Web: func(options ...web.Option) (*web.Server, error) {
			s := web.New(a, options...)
			s.API("/api", func(r *web.Router) {
				r.Get("/hello", func(c *web.Context) error { return c.JSON(200, nil) }).Name("hello")
			})
			return s, nil
		}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"Name":"hello"`)) {
		t.Fatal(out.String())
	}
}

// TestCleanupFailureIsReturned preserves provider cleanup errors.
func TestCleanupFailureIsReturned(t *testing.T) {
	failure := errors.New("close failed")
	err := Run(t.Context(), []string{"command", "list"}, Options{Factory: func(context.Context) (*Application, error) {
		a, e := app.New(&app.Options{Logger: slog.Default()})
		return &Application{App: a, Close: func(ctx context.Context) error {
			if ctx.Err() != nil {
				t.Fatal("cleanup canceled")
			}
			return failure
		}}, e
	}})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
}
