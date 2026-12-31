// Run with: go run ./examples/web
package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/config"
	"github.com/go-hypercube/go-hypercube/web"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
)

//go:embed views/*.html
var views embed.FS

func main() {
	if err := run(); err != nil {
		slog.Error("web application stopped", "error", err)
		os.Exit(1)
	}
}

// run constructs a SQL-free HTTP application and serves until cancellation.
func run() error {
	// This example explicitly enables local HTTP. Generated production projects
	// should supply a persistent APP_KEY and their selected resource drivers.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	cfg, err := config.NewEnvConfigFromString("HTTP_ADDR=127.0.0.1:8080\nHTTP_DEVELOPMENT=true\nAPP_KEY=" + base64.StdEncoding.EncodeToString(key))
	if err != nil {
		return err
	}
	application, err := app.New(&app.Options{Cache: memorycache.New(), Logger: slog.Default()})
	if err != nil {
		return err
	}
	templates, err := fs.Sub(views, "views")
	if err != nil {
		return err
	}
	masters, err := config.AppKeys(cfg)
	if err != nil {
		return err
	}
	csrfKeys, err := masters.Derive("csrf")
	if err != nil {
		return err
	}
	development, err := strconv.ParseBool(cfg.ReadString("HTTP_DEVELOPMENT"))
	if err != nil {
		return err
	}
	site := web.New(application, web.WithAddress(cfg.ReadString("HTTP_ADDR")), web.WithDevelopment(development), web.WithCSRFKeys(csrfKeys), web.WithTemplates(templates))
	site.Web(webRoutes)
	site.API("/api", apiRoutes)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("open the contact form", "url", "http://127.0.0.1:8080/contact")
	return site.Run(ctx)
}
