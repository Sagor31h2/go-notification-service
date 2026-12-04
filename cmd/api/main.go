package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Sagor31h2/go-notification-service/internal/app"
	"github.com/Sagor31h2/go-notification-service/internal/config"
	"github.com/Sagor31h2/go-notification-service/internal/observability"
	"github.com/Sagor31h2/go-notification-service/internal/persistence"
)

func main() {
	var cfg config.API
	var err error
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		err = migrate(&cfg)
	} else {
		err = app.Run("api", &cfg, func(ctx context.Context, d app.Deps) error {
			r := chi.NewRouter()
			r.Handle("/v1/health/*", observability.HealthHandlers(d.Checks))
			return observability.ServeHTTP(ctx, &http.Server{Addr: cfg.HTTPAddr, Handler: r, ReadHeaderTimeout: 5 * time.Second})
		})
	}
	if err != nil {
		os.Exit(1)
	}
}

func migrate(cfg *config.API) error {
	if err := config.Load(cfg); err != nil {
		slog.Error("load config", "service", "api", "error", err)
		return err
	}
	logger := observability.NewLogger(cfg.Common).With("service", "api")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := persistence.Migrate(ctx, cfg.DatabaseURL); err != nil {
		logger.Error("migrate failed", "error", err)
		return err
	}
	logger.Info("migrations applied")
	return nil
}
