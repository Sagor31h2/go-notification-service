// Package app is the shared bootstrap for every binary.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Sagor31h2/go-notification-service/internal/config"
	"github.com/Sagor31h2/go-notification-service/internal/observability"
	"github.com/Sagor31h2/go-notification-service/internal/persistence"
	"github.com/Sagor31h2/go-notification-service/internal/persistence/db"
)

const tracingShutdownTimeout = 5 * time.Second

// Configurer is a config that embeds config.Common.
type Configurer interface{ Base() *config.Common }

// Deps are the shared resources handed to a binary's setup function.
type Deps struct {
	Logger *slog.Logger
	Pool   *pgxpool.Pool
	Checks observability.Checks
}

// Setup runs a binary's own work and returns once ctx is cancelled and it has drained.
type Setup func(ctx context.Context, d Deps) error

// Run loads cfg, wires logging, tracing, Postgres and the ops server, runs
// setup (may be nil) until SIGINT or SIGTERM, then shuts down in order.
// It returns nil after a clean shutdown.
func Run(name string, cfg Configurer, setup Setup) error {
	if err := config.Load(cfg); err != nil {
		slog.Error("load config", "service", name, "error", err)
		return err
	}
	base := cfg.Base()
	logger := observability.NewLogger(*base).With("service", name)
	slog.SetDefault(logger)

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-sigCtx.Done()
		stop()
	}()

	err := run(sigCtx, logger, *base, setup)
	if err != nil {
		logger.Error("service failed", "error", err)
		return err
	}
	logger.Info("service stopped")
	return nil
}

func run(sigCtx context.Context, logger *slog.Logger, cfg config.Common, setup Setup) error {
	shutdownTracing, err := observability.InitTracing(sigCtx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(sigCtx), tracingShutdownTimeout)
		defer cancel()
		if err := shutdownTracing(ctx); err != nil {
			logger.Warn("shutdown tracing", "error", err)
		}
	}()

	pool, err := persistence.NewPool(sigCtx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	queries := db.New(pool)
	checks := observability.Checks{
		"postgres": func(ctx context.Context) error {
			_, err := queries.Ping(ctx)
			return err
		},
	}
	ops := &observability.OpsServer{Addr: cfg.OpsAddr, Checks: checks, Registry: observability.NewRegistry()}

	ctx, cancel := context.WithCancel(sigCtx)
	defer cancel()

	errc := make(chan error, 2)
	start := func(component string, fn func(context.Context) error) {
		go func() {
			err := fn(ctx)
			if err == nil && ctx.Err() == nil {
				err = errors.New("stopped before shutdown")
			}
			if err != nil {
				err = fmt.Errorf("%s: %w", component, err)
			}
			errc <- err
		}()
	}
	start("ops server", ops.Run)
	start("setup", func(ctx context.Context) error {
		if setup == nil {
			<-ctx.Done()
			return nil
		}
		return setup(ctx, Deps{Logger: logger, Pool: pool, Checks: checks})
	})

	logger.Info("service started", "ops_addr", cfg.OpsAddr)
	var errs []error
	for range 2 {
		if err := <-errc; err != nil && !errors.Is(err, context.Canceled) {
			errs = append(errs, err)
		}
		cancel()
	}
	return errors.Join(errs...)
}
