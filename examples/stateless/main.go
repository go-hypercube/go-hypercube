// Run with: go run ./examples/stateless
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/config"
	"github.com/go-hypercube/go-hypercube/web"
)

// main serves stateless HTTP with no database, cache, queue or session provider.
func main() {
	if err := run(); err != nil {
		slog.Error("HTTP application stopped", "error", err)
		os.Exit(1)
	}
}

// run serves until cancellation with bounded framework cleanup.
func run() error {
	cfg, err := config.NewEnvConfigFromString("HTTP_ADDR=127.0.0.1:8080")
	if err != nil {
		return err
	}
	application, err := app.New(&app.Options{Logger: slog.Default()})
	if err != nil {
		return err
	}
	site := web.New(application, web.WithAddress(cfg.ReadString("HTTP_ADDR")))
	site.Health("/health", nil)
	site.API("/api", func(r *web.Router) {
		r.Get("/ping", func(c *web.Context) error { return c.JSON(200, map[string]string{"message": "ok"}) })
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return site.Run(ctx)
}
