// Command browser-fixture serves deterministic inspection data on an ephemeral loopback port.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/inspect"
	"github.com/go-hypercube/go-hypercube/web"
)

// main owns the test server and drains it when the browser runner terminates the fixture.
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run creates explicit test-only access, seeds bounded fixtures and joins its serving goroutine.
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	i, err := inspect.New(inspect.Options{Previews: inspect.Previews{Content: true}, Redactor: func(_ context.Context, _, s string) (string, error) { return s, nil }})
	if err != nil {
		return err
	}
	a, err := app.New(&app.Options{Logger: slog.New(i.Handler(slog.NewTextHandler(io.Discard, nil)))})
	if err != nil {
		return err
	}
	if err := i.Attach(a); err != nil {
		return err
	}
	s := web.New(a)
	if err := i.Mount(s, "/inspect", func(*http.Request) bool { return true }); err != nil {
		return err
	}
	now := time.Now().Add(-time.Minute)
	for n := range 262 {
		id := fmt.Sprintf("request-%03d", n)
		for _, status := range []string{"started", "completed"} {
			i.Record(ctx, inspect.Observation{ID: id, Category: "requests", Title: fmt.Sprintf("GET /example/%d", n), RootID: "root", ActivityID: "root", Status: status, Time: now.Add(time.Duration(n) * time.Millisecond)})
		}
	}
	i.Record(ctx, inspect.Observation{ID: "job", Category: "jobs", Title: "send receipt", RootID: "root", MessageID: "message", Status: "failed", Error: "provider rejected", Instant: true})
	i.Record(ctx, inspect.Observation{ID: "hostile", Category: "logs", Title: `<img src=x onerror="window.workbenchInjected=true">`, Status: "completed", Instant: true})
	i.Record(ctx, inspect.Observation{ID: "mail", Category: "mail", Title: "HTML preview", Status: "completed", Instant: true, Data: map[string]string{"html": `<script>parent.workbenchInjected=true</script><img src="https://example.invalid/inspect-preview-tracker">`}})
	if err := i.Flush(ctx); err != nil {
		return err
	}
	h, err := s.Handler(ctx)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	server := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	fmt.Println("READY http://" + listener.Addr().String())
	<-ctx.Done()
	budget, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(budget); err != nil {
		return err
	}
	<-done
	if err := a.Shutdown(budget); err != nil {
		return err
	}
	return i.Close(budget)
}
